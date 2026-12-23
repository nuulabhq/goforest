package memory

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/core"
)

// Config configures the native engine.
type Config struct {
	// Store persists memories. Default: NewInMemoryStore().
	Store Store
	// LLM extracts and reconciles facts. Without it only verbatim adds
	// (infer: false) work.
	LLM core.LLM
	// Embedder enables vector search. Without it search is keyword-only.
	Embedder core.Embedder

	// ExtractionPrompt and ReconcilePrompt override the built-in prompts.
	ExtractionPrompt string
	ReconcilePrompt  string
	// MaxFacts caps the facts kept from one extraction. Default 50.
	MaxFacts int

	// CandidateLimit is how many similar memories are retrieved per fact
	// (from each of vector and keyword search) for reconciliation. Default 5.
	CandidateLimit int
	// VectorWeight and KeywordWeight weight the two result lists in
	// reciprocal rank fusion. Default 1 each; negative disables a list.
	VectorWeight  float64
	KeywordWeight float64
	// RRFK is the reciprocal rank fusion constant. Default 60.
	RRFK float64
	// RecencyWeight and ImportanceWeight boost recent and important memories
	// (final = relevance * (1 + wr*recency + wi*importance) / (1 + wr + wi)).
	// Default 0.1 each; negative disables.
	RecencyWeight    float64
	ImportanceWeight float64
	// RecencyHalfLife is the age at which the recency boost halves. Default 30 days.
	RecencyHalfLife time.Duration
	// MinSimilarity drops vector matches with a lower cosine similarity
	// before fusion. Default 0 (keep all).
	MinSimilarity float64

	// Now returns the current time (for tests). Default time.Now.
	Now func() time.Time
}

// Engine is the native long-term memory engine. It is safe for concurrent
// use: writes to the same scope are serialized inside the process (use one
// Engine per process and a shared Store such as pgstore to scale out).
type Engine struct {
	cfg     Config
	store   Store
	llm     core.LLM
	emb     core.Embedder
	stripes [64]chan struct{}
}

var _ Memory = (*Engine)(nil)

// New builds the native engine.
func New(cfg Config) *Engine {
	if cfg.Store == nil {
		cfg.Store = NewInMemoryStore()
	}
	if cfg.ExtractionPrompt == "" {
		cfg.ExtractionPrompt = ExtractionPrompt
	}
	if cfg.ReconcilePrompt == "" {
		cfg.ReconcilePrompt = ReconcilePrompt
	}
	if cfg.MaxFacts <= 0 {
		cfg.MaxFacts = 50
	}
	if cfg.CandidateLimit <= 0 {
		cfg.CandidateLimit = 5
	}
	cfg.VectorWeight = weight(cfg.VectorWeight, 1)
	cfg.KeywordWeight = weight(cfg.KeywordWeight, 1)
	cfg.RecencyWeight = weight(cfg.RecencyWeight, 0.1)
	cfg.ImportanceWeight = weight(cfg.ImportanceWeight, 0.1)
	if cfg.RRFK <= 0 {
		cfg.RRFK = 60
	}
	if cfg.RecencyHalfLife <= 0 {
		cfg.RecencyHalfLife = 30 * 24 * time.Hour
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	e := &Engine{cfg: cfg, store: cfg.Store, llm: cfg.LLM, emb: cfg.Embedder}
	for i := range e.stripes {
		e.stripes[i] = make(chan struct{}, 1)
	}
	return e
}

func weight(v, def float64) float64 {
	switch {
	case v < 0:
		return 0
	case v == 0:
		return def
	}
	return v
}

// Store returns the engine's store.
func (e *Engine) Store() Store { return e.store }

// Close closes the store.
func (e *Engine) Close() error { return e.store.Close() }

func (e *Engine) now() time.Time { return e.cfg.Now().UTC() }

// lock serializes writes to one scope (striped, so memory stays bounded).
func (e *Engine) lock(ctx context.Context, s Scope) (func(), error) {
	h := fnv.New32a()
	h.Write([]byte(s.String()))
	ch := e.stripes[h.Sum32()%uint32(len(e.stripes))]
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// NewID returns a random UUIDv4 string.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	x := hex.EncodeToString(b[:])
	return x[0:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:]
}

// TextHash returns the dedupe hash of a memory text (case and whitespace
// insensitive).
func TextHash(text string) string {
	norm := strings.Join(strings.Fields(strings.ToLower(text)), " ")
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:16])
}

// ---------------------------------------------------------------- Add

// Add implements Memory.
func (e *Engine) Add(ctx context.Context, req AddRequest) (*AddResult, error) {
	if req.Scope.IsZero() {
		return nil, errScopeRequired("add")
	}
	var msgs []Message
	for _, m := range req.AllMessages() {
		if strings.TrimSpace(m.Content) != "" {
			msgs = append(msgs, m)
		}
	}
	if len(msgs) == 0 {
		return nil, Invalidf("messages or text is required")
	}
	infer := e.llm != nil
	if req.Infer != nil {
		infer = *req.Infer
	}
	if infer && e.llm == nil {
		return nil, ErrNoLLM
	}
	if !infer {
		return e.addRaw(ctx, req, msgs)
	}
	facts, err := e.extract(ctx, msgs, req.Instructions)
	if err != nil {
		return nil, err
	}
	for i := range facts {
		facts[i].Categories = mergeCategories(facts[i].Categories, req.Categories)
	}
	if len(facts) == 0 {
		return &AddResult{Results: []Change{}}, nil
	}
	unlock, err := e.lock(ctx, req.Scope)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return e.reconcile(ctx, req, facts)
}

func (e *Engine) validFrom(req AddRequest) time.Time {
	if req.ValidFrom != nil && !req.ValidFrom.IsZero() {
		return req.ValidFrom.UTC()
	}
	return e.now()
}

func (e *Engine) newItem(req AddRequest, text string, cats []string, importance float64) Item {
	now := e.now()
	if importance <= 0 {
		importance = 0.5
	}
	return Item{
		ID:         NewID(),
		Text:       text,
		Scope:      req.Scope,
		Categories: cats,
		Metadata:   cloneMap(req.Metadata),
		Importance: math.Min(importance, 1),
		Hash:       TextHash(text),
		CreatedAt:  now,
		UpdatedAt:  now,
		ValidFrom:  e.validFrom(req),
		Version:    1,
	}
}

func (e *Engine) addRaw(ctx context.Context, req AddRequest, msgs []Message) (*AddResult, error) {
	unlock, err := e.lock(ctx, req.Scope)
	if err != nil {
		return nil, err
	}
	defer unlock()

	res := &AddResult{Results: []Change{}}
	var items []Item
	var events []Event
	seen := map[string]bool{}
	for _, m := range msgs {
		if strings.EqualFold(m.Role, "system") {
			continue
		}
		text := strings.TrimSpace(m.Content)
		h := TextHash(text)
		if seen[h] {
			continue
		}
		seen[h] = true
		if dup, err := e.findByHash(ctx, req.Scope, h); err != nil {
			return nil, err
		} else if dup != nil {
			res.Results = append(res.Results, Change{ID: dup.ID, Text: dup.Text, Event: EventNoop})
			continue
		}
		it := e.newItem(req, text, mergeCategories(nil, req.Categories), req.Importance)
		if m.Role != "" {
			if it.Metadata == nil {
				it.Metadata = map[string]any{}
			}
			if _, ok := it.Metadata["role"]; !ok {
				it.Metadata["role"] = m.Role
			}
		}
		items = append(items, it)
	}
	if err := e.embedItems(ctx, items); err != nil {
		return nil, err
	}
	for _, it := range items {
		events = append(events, Event{ID: NewID(), MemoryID: it.ID, Type: EventAdd, NewText: it.Text, CreatedAt: it.CreatedAt})
		res.Results = append(res.Results, Change{ID: it.ID, Text: it.Text, Event: EventAdd})
	}
	if len(items) > 0 {
		if err := e.store.Apply(ctx, items, events); err != nil {
			return nil, err
		}
	}
	return res, nil
}

func (e *Engine) findByHash(ctx context.Context, scope Scope, hash string) (*Item, error) {
	list, err := e.store.List(ctx, Filter{Scope: scope, Hash: hash, Limit: 1})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

// embedItems sets the embedding of items that lack one, in one batch.
func (e *Engine) embedItems(ctx context.Context, items []Item) error {
	if e.emb == nil {
		return nil
	}
	var idx []int
	var texts []string
	for i := range items {
		if len(items[i].Embedding) == 0 {
			idx = append(idx, i)
			texts = append(texts, items[i].Text)
		}
	}
	if len(texts) == 0 {
		return nil
	}
	vecs, err := e.emb.Embed(ctx, texts)
	if err != nil {
		return fmt.Errorf("memory: embed: %w", err)
	}
	if len(vecs) != len(texts) {
		return fmt.Errorf("memory: embed: got %d vectors for %d texts", len(vecs), len(texts))
	}
	for j, i := range idx {
		items[i].Embedding = vecs[j]
	}
	return nil
}

func (e *Engine) extract(ctx context.Context, msgs []Message, instructions string) ([]extractedFact, error) {
	sys := e.cfg.ExtractionPrompt + "\n\nToday's date: " + e.now().Format("2006-01-02") + "."
	if strings.TrimSpace(instructions) != "" {
		sys += "\n\nAdditional instructions:\n" + instructions
	}
	var sb strings.Builder
	sb.WriteString("Conversation:\n")
	for _, m := range msgs {
		role := m.Role
		if role == "" {
			role = "user"
		}
		sb.WriteString(role + ": " + m.Content + "\n")
	}
	sb.WriteString("\nExtract the facts as JSON.")
	var out extractedFacts
	if err := e.askJSON(ctx, sys, sb.String(), &out); err != nil {
		return nil, fmt.Errorf("memory: fact extraction: %w", err)
	}
	var facts []extractedFact
	seen := map[string]bool{}
	for _, f := range out.Facts {
		f.Text = strings.TrimSpace(f.Text)
		h := TextHash(f.Text)
		if f.Text == "" || seen[h] {
			continue
		}
		seen[h] = true
		if f.Importance < 0 {
			f.Importance = 0
		}
		f.Importance = math.Min(f.Importance, 1)
		facts = append(facts, f)
		if len(facts) == e.cfg.MaxFacts {
			break
		}
	}
	return facts, nil
}

// askJSON calls the LLM and parses its JSON reply, retrying once on a parse error.
func (e *Engine) askJSON(ctx context.Context, system, user string, v any) error {
	msgs := []core.Message{{Role: core.RoleSystem, Content: system}, {Role: core.RoleUser, Content: user}}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		reply, err := e.llm.GenerateChat(ctx, msgs, core.WithTemperature(0))
		if err != nil {
			return err
		}
		if lastErr = ParseJSON(reply, v); lastErr == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		msgs = append(msgs,
			core.Message{Role: core.RoleAssistant, Content: reply},
			core.Message{Role: core.RoleUser, Content: "That was not valid JSON in the required shape (" + lastErr.Error() + "). Reply with only the JSON object."})
	}
	return lastErr
}

func (e *Engine) reconcile(ctx context.Context, req AddRequest, facts []extractedFact) (*AddResult, error) {
	// Embed the facts once; the vectors serve both retrieval and storage.
	var vecs [][]float32
	if e.emb != nil {
		texts := make([]string, len(facts))
		for i, f := range facts {
			texts[i] = f.Text
		}
		var err error
		vecs, err = e.emb.Embed(ctx, texts)
		if err != nil {
			return nil, fmt.Errorf("memory: embed: %w", err)
		}
		if len(vecs) != len(texts) {
			return nil, fmt.Errorf("memory: embed: got %d vectors for %d texts", len(vecs), len(texts))
		}
	}

	// Retrieve similar current memories in the same scope.
	f := Filter{Scope: req.Scope}
	var candIDs []string
	cands := map[string]Item{}
	addCand := func(it Item) {
		if _, ok := cands[it.ID]; !ok {
			cands[it.ID] = it
			candIDs = append(candIDs, it.ID)
		}
	}
	dupOf := make([]string, len(facts))
	for i, fact := range facts {
		if dup, err := e.findByHash(ctx, req.Scope, TextHash(fact.Text)); err != nil {
			return nil, err
		} else if dup != nil {
			dupOf[i] = dup.ID
			addCand(*dup)
			continue
		}
		if vecs != nil {
			hits, err := e.store.SearchVector(ctx, vecs[i], f, e.cfg.CandidateLimit)
			if err != nil {
				return nil, err
			}
			for _, h := range hits {
				addCand(h.Item)
			}
		}
		hits, err := e.store.SearchKeyword(ctx, fact.Text, f, e.cfg.CandidateLimit)
		if err != nil {
			return nil, err
		}
		for _, h := range hits {
			addCand(h.Item)
		}
	}

	// Ask the LLM to decide, unless there is nothing to reconcile against.
	byFact := map[int][]decision{}
	needLLM := false
	for i := range facts {
		if dupOf[i] == "" && len(cands) > 0 {
			needLLM = true
		}
	}
	tempIDs := map[string]string{} // temp id -> real id
	if needLLM {
		type cand struct {
			ID        string `json:"id"`
			Text      string `json:"text"`
			ValidFrom string `json:"valid_from"`
		}
		list := make([]cand, 0, len(candIDs))
		for i, id := range candIDs {
			tid := strconv.Itoa(i)
			tempIDs[tid] = id
			list = append(list, cand{ID: tid, Text: cands[id].Text, ValidFrom: cands[id].ValidFrom.Format("2006-01-02")})
		}
		var sb strings.Builder
		sb.WriteString("Today's date: " + e.now().Format("2006-01-02") + "\n\nNEW FACTS:\n")
		for i, fact := range facts {
			if dupOf[i] == "" {
				sb.WriteString(fmt.Sprintf("%d. %s\n", i, fact.Text))
			}
		}
		existing, _ := json.Marshal(list)
		sb.WriteString("\nEXISTING MEMORIES:\n" + string(existing) + "\n\nReturn the decisions as JSON.")
		var out decisions
		if err := e.askJSON(ctx, e.cfg.ReconcilePrompt, sb.String(), &out); err != nil {
			return nil, fmt.Errorf("memory: reconcile: %w", err)
		}
		for _, d := range out.Decisions {
			if d.Fact >= 0 && d.Fact < len(facts) {
				byFact[d.Fact] = append(byFact[d.Fact], d)
			}
		}
	}

	// Apply the decisions against a working copy of the touched memories.
	now := e.now()
	vf := e.validFrom(req)
	res := &AddResult{Results: []Change{}}
	work := map[string]*Item{} // working copies of memories seen in this batch
	dirty := map[string]bool{} // the ones to write back
	var order []string
	var archived []Item
	var events []Event
	touch := func(id string) {
		if !dirty[id] {
			dirty[id] = true
			order = append(order, id)
		}
	}
	current := func(id string) *Item {
		if it, ok := work[id]; ok {
			return it
		}
		it, ok := cands[id]
		if !ok {
			return nil
		}
		c := it.Clone()
		work[id] = &c
		return &c
	}
	resolve := func(tid string) string {
		if id, ok := tempIDs[tid]; ok {
			return id
		}
		if _, ok := cands[tid]; ok { // the model echoed a real id
			return tid
		}
		return ""
	}
	add := func(fact extractedFact, i int) *Item {
		it := e.newItem(req, fact.Text, fact.Categories, fact.Importance)
		if vecs != nil {
			it.Embedding = vecs[i]
		}
		work[it.ID] = &it
		touch(it.ID)
		events = append(events, Event{ID: NewID(), MemoryID: it.ID, Type: EventAdd, NewText: it.Text, CreatedAt: now})
		res.Results = append(res.Results, Change{ID: it.ID, Text: it.Text, Event: EventAdd})
		return &it
	}

	for i, fact := range facts {
		if dupOf[i] != "" {
			res.Results = append(res.Results, Change{ID: dupOf[i], Text: cands[dupOf[i]].Text, Event: EventNoop})
			continue
		}
		var inv []decision
		var upd, noop *decision
		for _, d := range byFact[i] {
			d := d
			id := resolve(d.ID)
			switch EventType(d.Event) {
			case EventInvalidate:
				if id != "" {
					d.ID = id
					inv = append(inv, d)
				}
			case EventUpdate:
				if id != "" && upd == nil {
					d.ID = id
					upd = &d
				}
			case EventNoop:
				if noop == nil {
					d.ID = id
					noop = &d
				}
			}
		}
		switch {
		case len(inv) > 0:
			type target struct {
				item   *Item
				reason string
			}
			var live []target
			seen := map[string]bool{}
			for _, d := range inv {
				if old := current(d.ID); old != nil && old.Current() && !seen[d.ID] {
					seen[d.ID] = true
					live = append(live, target{old, d.Reason})
				}
			}
			nw := add(fact, i)
			for _, tg := range live {
				old := tg.item
				end := vf
				if end.Before(old.ValidFrom) {
					end = old.ValidFrom
				}
				old.ValidTo = &end
				old.SupersededBy = nw.ID
				old.UpdatedAt = now
				touch(old.ID)
				events = append(events, Event{ID: NewID(), MemoryID: old.ID, Type: EventInvalidate, OldText: old.Text, RelatedID: nw.ID, Reason: tg.reason, CreatedAt: now})
				res.Results = append(res.Results, Change{ID: old.ID, Text: old.Text, Event: EventInvalidate, PreviousText: old.Text, SupersededBy: nw.ID})
			}
		case upd != nil:
			old := current(upd.ID)
			if old == nil || !old.Current() {
				add(fact, i)
				continue
			}
			text := upd.Text
			if text == "" {
				text = fact.Text
			}
			if TextHash(text) == old.Hash {
				res.Results = append(res.Results, Change{ID: old.ID, Text: old.Text, Event: EventNoop})
				continue
			}
			prev := old.Text
			arch := e.revise(old, text, now)
			touch(old.ID)
			if text == fact.Text && vecs != nil {
				old.Embedding = vecs[i]
			}
			old.Categories = mergeCategories(old.Categories, fact.Categories)
			old.Importance = math.Max(old.Importance, fact.Importance)
			for k, v := range req.Metadata {
				if old.Metadata == nil {
					old.Metadata = map[string]any{}
				}
				old.Metadata[k] = v
			}
			archived = append(archived, arch)
			events = append(events, Event{ID: NewID(), MemoryID: old.ID, Type: EventUpdate, OldText: prev, NewText: old.Text, RelatedID: arch.ID, Reason: upd.Reason, CreatedAt: now})
			res.Results = append(res.Results, Change{ID: old.ID, Text: old.Text, Event: EventUpdate, PreviousText: prev})
		case noop != nil:
			if old := current(noop.ID); noop.ID != "" && old != nil {
				res.Results = append(res.Results, Change{ID: old.ID, Text: old.Text, Event: EventNoop})
			} else {
				res.Results = append(res.Results, Change{Text: fact.Text, Event: EventNoop})
			}
		default:
			add(fact, i)
		}
	}

	items := make([]Item, 0, len(order)+len(archived))
	for _, id := range order {
		items = append(items, *work[id])
	}
	items = append(items, archived...)
	if err := e.embedItems(ctx, items); err != nil {
		return nil, err
	}
	if len(events) > 0 {
		if err := e.store.Apply(ctx, items, events); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// revise changes the text of live memory it (in place) and returns the
// archived copy of its previous version. The caller re-embeds it.
func (e *Engine) revise(it *Item, text string, now time.Time) Item {
	arch := it.Clone()
	arch.ID = NewID()
	arch.ValidTo = &now
	arch.SupersededBy = it.ID
	arch.VersionOf = it.ID
	arch.UpdatedAt = now
	if arch.ValidTo.Before(arch.ValidFrom) {
		arch.ValidFrom = now
	}

	it.Text = text
	it.Hash = TextHash(text)
	it.Embedding = nil
	it.UpdatedAt = now
	it.ValidFrom = now
	it.Version++
	return arch
}

func mergeCategories(a, b []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, list := range [][]string{a, b} {
		for _, c := range list {
			c = strings.ToLower(strings.TrimSpace(c))
			if c != "" && !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	return out
}

func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// ---------------------------------------------------------------- Search

// Search implements Memory with hybrid retrieval: vector and keyword result
// lists are fused with reciprocal rank fusion, then weighted by recency and
// importance.
func (e *Engine) Search(ctx context.Context, req SearchRequest) ([]Hit, error) {
	q := strings.TrimSpace(req.Query)
	if q == "" {
		return nil, Invalidf("query is required")
	}
	limit := clampLimit(req.Limit, 10)
	f := Filter{Scope: req.Scope, Metadata: req.Filters, Categories: req.Categories, AsOf: req.AsOf, IncludeInvalid: req.IncludeInvalid}
	k := limit * 3
	if k < 30 {
		k = 30
	}

	type acc struct {
		item         Item
		rrf, vec, kw float64
	}
	fused := map[string]*acc{}
	get := func(it Item) *acc {
		a, ok := fused[it.ID]
		if !ok {
			a = &acc{item: it}
			fused[it.ID] = a
		}
		return a
	}
	maxRRF := 0.0
	if e.emb != nil && e.cfg.VectorWeight > 0 {
		vec, err := e.emb.EmbedQuery(ctx, q)
		if err != nil {
			return nil, fmt.Errorf("memory: embed query: %w", err)
		}
		hits, err := e.store.SearchVector(ctx, vec, f, k)
		if err != nil {
			return nil, err
		}
		rank := 0
		for _, h := range hits {
			if h.Score < e.cfg.MinSimilarity {
				continue
			}
			a := get(h.Item)
			a.vec = h.Score
			a.rrf += e.cfg.VectorWeight / (e.cfg.RRFK + float64(rank) + 1)
			rank++
		}
		maxRRF += e.cfg.VectorWeight / (e.cfg.RRFK + 1)
	}
	if e.cfg.KeywordWeight > 0 {
		hits, err := e.store.SearchKeyword(ctx, q, f, k)
		if err != nil {
			return nil, err
		}
		for rank, h := range hits {
			a := get(h.Item)
			a.kw = h.Score
			a.rrf += e.cfg.KeywordWeight / (e.cfg.RRFK + float64(rank) + 1)
		}
		maxRRF += e.cfg.KeywordWeight / (e.cfg.RRFK + 1)
	}
	if maxRRF == 0 {
		return []Hit{}, nil
	}

	ref := e.now()
	if req.AsOf != nil {
		ref = req.AsOf.UTC()
	}
	wr, wi := e.cfg.RecencyWeight, e.cfg.ImportanceWeight
	out := make([]Hit, 0, len(fused))
	for _, a := range fused {
		rel := a.rrf / maxRRF
		age := ref.Sub(a.item.UpdatedAt)
		if age < 0 {
			age = 0
		}
		rec := math.Exp(-math.Ln2 * float64(age) / float64(e.cfg.RecencyHalfLife))
		score := rel * (1 + wr*rec + wi*a.item.Importance) / (1 + wr + wi)
		if score < req.Threshold {
			continue
		}
		out = append(out, Hit{Item: a.item, Score: score, VectorScore: a.vec, KeywordScore: a.kw})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func clampLimit(n, def int) int {
	if n <= 0 {
		return def
	}
	if n > 1000 {
		return 1000
	}
	return n
}

// ---------------------------------------------------------------- CRUD

// Get implements Memory.
func (e *Engine) Get(ctx context.Context, id string) (*Item, error) {
	if id == "" {
		return nil, Invalidf("id is required")
	}
	return e.store.Get(ctx, id)
}

// List implements Memory.
func (e *Engine) List(ctx context.Context, req ListRequest) ([]Item, error) {
	return e.store.List(ctx, Filter{
		Scope: req.Scope, Metadata: req.Filters, Categories: req.Categories,
		AsOf: req.AsOf, IncludeInvalid: req.IncludeInvalid,
		Limit: clampLimit(req.Limit, 100), Offset: max(req.Offset, 0),
	})
}

// Update implements Memory. A text change archives the previous version
// (ValidTo set, VersionOf = id) and keeps the ID stable.
func (e *Engine) Update(ctx context.Context, id, text string, metadata map[string]any) (*Item, error) {
	text = strings.TrimSpace(text)
	if text == "" && metadata == nil {
		return nil, Invalidf("text or metadata is required")
	}
	it, err := e.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	unlock, err := e.lock(ctx, it.Scope)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if it, err = e.store.Get(ctx, id); err != nil {
		return nil, err
	}
	if !it.Current() {
		return nil, Invalidf("memory %s is no longer current and cannot be updated", id)
	}
	now := e.now()
	var items []Item
	ev := Event{ID: NewID(), MemoryID: id, Type: EventUpdate, OldText: it.Text, NewText: it.Text, CreatedAt: now, Reason: "manual update"}
	if text != "" && TextHash(text) != it.Hash {
		arch := e.revise(it, text, now)
		ev.NewText = text
		ev.RelatedID = arch.ID
		items = append(items, arch)
	}
	if metadata != nil {
		it.Metadata = cloneMap(metadata)
		it.UpdatedAt = now
	}
	items = append([]Item{*it}, items...)
	if err := e.embedItems(ctx, items[:1]); err != nil {
		return nil, err
	}
	if err := e.store.Apply(ctx, items, []Event{ev}); err != nil {
		return nil, err
	}
	out := items[0].Clone()
	return &out, nil
}

// Invalidate marks a current memory as no longer true without deleting it.
func (e *Engine) Invalidate(ctx context.Context, id, reason string) (*Item, error) {
	it, err := e.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	unlock, err := e.lock(ctx, it.Scope)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if it, err = e.store.Get(ctx, id); err != nil {
		return nil, err
	}
	if !it.Current() {
		return it, nil
	}
	now := e.now()
	it.ValidTo = &now
	it.UpdatedAt = now
	ev := Event{ID: NewID(), MemoryID: id, Type: EventInvalidate, OldText: it.Text, Reason: reason, CreatedAt: now}
	if err := e.store.Apply(ctx, []Item{*it}, []Event{ev}); err != nil {
		return nil, err
	}
	return it, nil
}

// Delete implements Memory.
func (e *Engine) Delete(ctx context.Context, id string) error {
	if id == "" {
		return Invalidf("id is required")
	}
	return e.store.Delete(ctx, id)
}

// History implements Memory.
func (e *Engine) History(ctx context.Context, id string) ([]Event, error) {
	if id == "" {
		return nil, Invalidf("id is required")
	}
	evs, err := e.store.Events(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(evs) == 0 {
		if _, err := e.store.Get(ctx, id); err != nil {
			return nil, err
		}
	}
	return evs, nil
}

// DeleteAll implements Memory.
func (e *Engine) DeleteAll(ctx context.Context, scope Scope) error {
	if scope.IsZero() {
		return errScopeRequired("delete all")
	}
	_, err := e.store.DeleteScope(ctx, scope)
	return err
}

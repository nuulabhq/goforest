package gateway

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/trace"
)

// RoutedModel implements core.LLM, core.ToolLLM, core.ToolStreamer and
// core.Embedder (core.UsageEmbedder) with automatic routing & failover.
type RoutedModel struct {
	gateway   *Gateway
	modelSpec string
	routing   RoutingOptions
	embedding bool // created by Gateway.EmbeddingModel
}

var (
	_ core.ToolLLM       = (*RoutedModel)(nil)
	_ core.ToolStreamer  = (*RoutedModel)(nil)
	_ core.UsageEmbedder = (*RoutedModel)(nil)
)

// Candidate is one provider/model attempt in a RoutedModel's failover order.
type Candidate struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	BYOK     bool   `json:"byok,omitempty"`
}

type target struct {
	provider string
	model    string
	apiKey   string
	isBYOK   bool
}

// Spec returns the model spec the RoutedModel was created with.
func (rm *RoutedModel) Spec() string { return rm.modelSpec }

// Candidates returns the ordered provider/model attempts for chat calls
// (for a RoutedModel from EmbeddingModel: for embedding calls), ignoring
// cooldowns.
func (rm *RoutedModel) Candidates() []Candidate {
	ts := rm.resolveTargets(rm.embedding)
	out := make([]Candidate, 0, len(ts))
	for _, t := range ts {
		out = append(out, Candidate{Provider: t.provider, Model: t.model, BYOK: t.isBYOK})
	}
	return out
}

// resolveTargets lists attempts in order: the primary spec's candidates, then
// each fallback spec's. Within a spec, candidates are ordered by
// RoutingOptions.Order, then Sort, then provider Priority (desc) and name.
// For an explicit "provider/model" spec the named provider comes before the
// Vercel proxy unless Order/Sort say otherwise.
func (rm *RoutedModel) resolveTargets(embedding bool) []target {
	g := rm.gateway
	g.mu.RLock()
	defer g.mu.RUnlock()

	onlySet := make(map[string]bool, len(rm.routing.Only))
	for _, p := range rm.routing.Only {
		onlySet[normalizeProvider(p)] = true
	}
	allowed := func(name string) bool {
		if len(onlySet) > 0 && !onlySet[name] {
			return false
		}
		pc := g.providers[name]
		if pc == nil {
			return false
		}
		if embedding && pc.EmbedderFactory == nil && pc.Factory == nil {
			return false
		}
		return true
	}
	modelFor := func(provider, model string) string {
		if embedding && !rm.embedding && !looksLikeEmbeddingModel(model) {
			// A chat RoutedModel asked for embeddings: use the provider's
			// embedding default instead of the chat model name.
			model = DefaultModelAlias
		}
		return g.resolveModelName(provider, model, embedding)
	}
	addProvider := func(group []target, provider, model string) []target {
		pc := g.providers[provider]
		if model == "" {
			return group
		}
		if pc.BYOKKey != "" {
			group = append(group, target{provider: provider, model: model, apiKey: pc.BYOKKey, isBYOK: true})
			if rm.routing.AllowBYOKFallback && pc.APIKey != "" {
				group = append(group, target{provider: provider, model: model, apiKey: pc.APIKey})
			}
			return group
		}
		return append(group, target{provider: provider, model: model, apiKey: pc.APIKey})
	}
	viaVercel := func(group []target, provider, model string) []target {
		if provider == "vercel" || !allowed("vercel") {
			return group
		}
		// Resolve aliases with the upstream provider's defaults, then send the
		// full "provider/model" id through the gateway.
		resolved := modelFor(provider, model)
		if resolved == "" {
			return group
		}
		return addProvider(group, "vercel", provider+"/"+resolved)
	}

	names := make([]string, 0, len(g.providers))
	for name := range g.providers {
		names = append(names, name)
	}
	sort.Strings(names)

	var out []target
	seen := map[string]bool{}
	specs := append([]string{rm.modelSpec}, rm.routing.Fallbacks...)
	for i, spec := range specs {
		if i > 0 && strings.TrimSpace(spec) == "" {
			continue
		}
		var group []target
		explicit := false
		prov, model := ParseModelID(strings.TrimSpace(spec))
		switch {
		case prov != "":
			explicit = true
			if allowed(prov) {
				group = addProvider(group, prov, modelFor(prov, model))
			}
			group = viaVercel(group, prov, model)
		case IsDefaultModel(model):
			for _, name := range names {
				if allowed(name) {
					group = addProvider(group, name, modelFor(name, model))
				}
			}
		default:
			// Bare name: providers that own the model family or declare the
			// alias; otherwise every provider.
			owner := inferProvider(model)
			var specific []string
			for _, name := range names {
				pc := g.providers[name]
				_, aliased := pc.DefaultModels[model]
				if (name == owner || aliased) && allowed(name) {
					specific = append(specific, name)
				}
			}
			if len(specific) > 0 || owner != "" {
				for _, name := range specific {
					group = addProvider(group, name, modelFor(name, model))
				}
				if owner != "" {
					group = viaVercel(group, owner, model)
				}
			} else {
				for _, name := range names {
					if allowed(name) {
						group = addProvider(group, name, modelFor(name, model))
					}
				}
			}
		}

		if !explicit || len(rm.routing.Order) > 0 || (rm.routing.Sort != "" && rm.routing.Sort != SortDefault) {
			rm.sortGroupLocked(group)
		}
		for _, t := range group {
			key := t.provider + "\x00" + t.model + "\x00" + t.apiKey
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, t)
		}
	}
	return out
}

// sortGroupLocked orders candidates by Order rank, Sort metric, Priority
// (desc) and name. Caller holds the gateway read lock.
func (rm *RoutedModel) sortGroupLocked(group []target) {
	g := rm.gateway
	rank := make(map[string]int, len(rm.routing.Order))
	for i, p := range rm.routing.Order {
		if _, dup := rank[normalizeProvider(p)]; !dup {
			rank[normalizeProvider(p)] = i
		}
	}
	stats := func(name string) ProviderStats {
		if st := g.stats[name]; st != nil {
			return *st
		}
		return ProviderStats{}
	}
	cfg := func(name string) ProviderConfig {
		if pc := g.providers[name]; pc != nil {
			return *pc
		}
		return ProviderConfig{Name: name}
	}
	sort.SliceStable(group, func(i, j int) bool {
		a, b := group[i].provider, group[j].provider
		if a == b {
			return false // keep BYOK before platform key
		}
		if len(rank) > 0 {
			ri, okI := rank[a]
			rj, okJ := rank[b]
			if okI != okJ {
				return okI
			}
			if okI && ri != rj {
				return ri < rj
			}
		}
		switch rm.routing.Sort {
		case SortCost:
			ci, cj := cfg(a).CostPer1K, cfg(b).CostPer1K
			if ci != cj {
				return ci < cj
			}
		case SortLatency:
			si, sj := stats(a), stats(b)
			if si.AvgLatencyMs != sj.AvgLatencyMs {
				return si.AvgLatencyMs < sj.AvgLatencyMs
			}
		case SortUptime:
			si, sj := stats(a), stats(b)
			ui, uj := uptimeScore(&si), uptimeScore(&sj)
			if ui != uj {
				return ui > uj
			}
		}
		pi, pj := cfg(a).Priority, cfg(b).Priority
		if pi != pj {
			return pi > pj
		}
		return a < b
	})
}

// attempt runs one target. A nil error means success; errUnsupported skips
// the target without recording a failure. The returned usage is recorded
// unless deferUsage is true (streams record usage when they finish).
//
// ctx passed to the attempt carries the attempt's llm span. An attempt that
// returns deferUsage=true hands a stream back; the stream wrapper
// (trackStream) ends the span when the stream finishes.
type attemptFunc func(ctx context.Context, tgt target, pc *ProviderConfig) (usage core.Usage, deferUsage bool, err error)

// TracesLLMCalls implements trace.SelfTracer: the gateway records one llm
// span per provider attempt, so callers must not wrap it in another.
func (rm *RoutedModel) TracesLLMCalls() bool { return true }

func (rm *RoutedModel) executeWithFailover(ctx context.Context, op string, input any, fn attemptFunc) error {
	embedding := op == opEmbed
	targets := rm.resolveTargets(embedding)
	if len(targets) == 0 {
		kind := "model"
		if embedding {
			kind = "embedding model"
		}
		return fmt.Errorf("gateway: no eligible provider registered for %s %q", kind, rm.modelSpec)
	}

	var last error
	var errs []string
	var activeTargets, coolingTargets []target
	now := time.Now()
	rm.gateway.mu.RLock()
	for _, tgt := range targets {
		st := rm.gateway.stats[tgt.provider]
		if st != nil && !st.CooldownUntil.IsZero() && now.Before(st.CooldownUntil) {
			coolingTargets = append(coolingTargets, tgt)
		} else {
			activeTargets = append(activeTargets, tgt)
		}
	}
	rm.gateway.mu.RUnlock()

	orderedTargets := append(activeTargets, coolingTargets...)
	for i, tgt := range orderedTargets {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err.Error())
			break
		}
		rm.gateway.mu.RLock()
		pc := rm.gateway.providers[tgt.provider]
		rm.gateway.mu.RUnlock()
		if pc == nil {
			continue
		}
		actx, span := rm.startAttempt(ctx, op, input, tgt, i+1, i >= len(activeTargets))
		start := time.Now()
		usage, deferUsage, err := fn(actx, tgt, pc)
		last = err
		if errors.Is(err, errUnsupported) {
			span.SetAttr("skipped", true)
			span.EndStatus(trace.StatusCancelled, err.Error())
			errs = append(errs, fmt.Sprintf("%s/%s: %v", tgt.provider, tgt.model, err))
			continue
		}
		elapsedMs := float64(time.Since(start).Microseconds()) / 1000.0
		tokens := usage.AccountedTokens()
		if deferUsage {
			tokens = 0
		}
		var pe *core.ProviderError
		if ctx.Err() != nil || (errors.As(err, &pe) && !pe.Temporary()) {
			rm.finishAttempt(span, tgt, pc, err, usage, deferUsage, elapsedMs)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		rm.gateway.recordStat(tgt.provider, err, elapsedMs, tokens)
		if err != nil && i+1 < len(orderedTargets) {
			rm.traceFailover(ctx, span, tgt, orderedTargets[i+1], err)
		}
		rm.finishAttempt(span, tgt, pc, err, usage, deferUsage, elapsedMs)
		if err == nil {
			return nil
		}
		errs = append(errs, fmt.Sprintf("%s/%s: %v", tgt.provider, tgt.model, err))
	}

	if last != nil {
		return &routeError{fmt.Sprintf("gateway: all providers failed for %q: %s", rm.modelSpec, strings.Join(errs, "; ")), last}
	}
	return fmt.Errorf("gateway: all providers failed for %q: %s", rm.modelSpec, strings.Join(errs, "; "))
}

func (rm *RoutedModel) chatClient(tgt target, pc *ProviderConfig) (core.LLM, error) {
	if pc.Factory == nil {
		return nil, errUnsupported
	}
	client := pc.Factory(tgt.model, tgt.apiKey)
	if client == nil {
		return nil, errUnsupported
	}
	return client, nil
}

func applyOptions(opts []core.Option) core.CallOptions {
	var o core.CallOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

func toChatMessages(messages []core.Message) []core.ChatMessage {
	out := make([]core.ChatMessage, 0, len(messages))
	for _, m := range messages {
		out = append(out, core.ChatMessage{Role: m.Role, Content: m.Content, Parts: m.Parts})
	}
	return out
}

// Generate implements core.LLM.
func (rm *RoutedModel) Generate(ctx context.Context, prompt string, opts ...core.Option) (string, error) {
	return rm.GenerateChat(ctx, []core.Message{{Role: core.RoleUser, Content: prompt}}, opts...)
}

// GenerateChat implements core.LLM. Providers implementing core.ToolLLM are
// called through GenerateWithTools so token usage is recorded.
func (rm *RoutedModel) GenerateChat(ctx context.Context, messages []core.Message, opts ...core.Option) (string, error) {
	var out string
	err := rm.executeWithFailover(ctx, opChat, messages, func(ctx context.Context, tgt target, pc *ProviderConfig) (core.Usage, bool, error) {
		client, err := rm.chatClient(tgt, pc)
		if err != nil {
			return core.Usage{}, false, err
		}
		if tl, ok := client.(core.ToolLLM); ok {
			res, err := tl.GenerateWithTools(ctx, core.ModelRequest{
				Messages: toChatMessages(messages),
				Options:  applyOptions(opts),
			})
			if err != nil {
				return core.Usage{}, false, err
			}
			out = res.Text
			setResponse(ctx, res)
			return res.Usage, false, nil
		}
		res, err := client.GenerateChat(ctx, messages, opts...)
		if err == nil {
			out = res
			trace.FromContext(ctx).SetOutput(res)
		}
		return core.Usage{}, false, err
	})
	return out, err
}

// Stream implements core.LLM.
func (rm *RoutedModel) Stream(ctx context.Context, prompt string, opts ...core.Option) (<-chan string, error) {
	return rm.StreamChat(ctx, []core.Message{{Role: core.RoleUser, Content: prompt}}, opts...)
}

// StreamChat implements core.LLM. Failover happens while opening the stream;
// usage is recorded when the stream finishes for providers that report it.
func (rm *RoutedModel) StreamChat(ctx context.Context, messages []core.Message, opts ...core.Option) (<-chan string, error) {
	events, err := rm.StreamWithTools(ctx, core.ModelRequest{
		Messages: toChatMessages(messages),
		Options:  applyOptions(opts),
	})
	if err != nil {
		return nil, err
	}
	ch := make(chan string)
	go func() {
		defer close(ch)
		for ev := range events {
			if ev.TextDelta == "" {
				continue
			}
			select {
			case ch <- ev.TextDelta:
			case <-ctx.Done():
				for range events {
				}
				return
			}
		}
	}()
	return ch, nil
}

// StreamWithTools implements core.ToolStreamer. Providers without native
// tool streaming fall back to StreamChat (when no tools are requested) or to
// a single GenerateWithTools call delivered as one event.
func (rm *RoutedModel) StreamWithTools(ctx context.Context, req core.ModelRequest) (<-chan core.ModelStreamEvent, error) {
	var out <-chan core.ModelStreamEvent
	err := rm.executeWithFailover(ctx, opStream, req, func(ctx context.Context, tgt target, pc *ProviderConfig) (core.Usage, bool, error) {
		client, err := rm.chatClient(tgt, pc)
		if err != nil {
			return core.Usage{}, false, err
		}
		if ts, ok := client.(core.ToolStreamer); ok {
			events, err := ts.StreamWithTools(ctx, req)
			if err != nil {
				return core.Usage{}, false, err
			}
			if events == nil {
				return core.Usage{}, false, errors.New("gateway: provider returned nil event stream")
			}
			out = rm.trackStream(ctx, tgt.provider, pc.CostPer1K, events)
			return core.Usage{}, true, nil
		}
		if len(req.Tools) == 0 {
			msgs := make([]core.Message, 0, len(req.Messages)+1)
			if req.System != "" {
				msgs = append(msgs, core.Message{Role: core.RoleSystem, Content: req.System})
			}
			for _, m := range req.Messages {
				msgs = append(msgs, core.Message{Role: m.Role, Content: m.Content})
			}
			opts := callOptionsToOptions(req.Options)
			chunks, err := client.StreamChat(ctx, msgs, opts...)
			if err != nil {
				return core.Usage{}, false, err
			}
			if chunks == nil {
				return core.Usage{}, false, errors.New("gateway: provider returned nil text stream")
			}
			out = rm.trackStream(ctx, tgt.provider, pc.CostPer1K, textToEvents(ctx, chunks))
			return core.Usage{}, true, nil
		}
		resp, usage, err := generateWithClient(ctx, client, req)
		if err != nil {
			return core.Usage{}, false, err
		}
		setResponse(ctx, resp)
		ch := make(chan core.ModelStreamEvent, 2)
		if resp.Text != "" {
			ch <- core.ModelStreamEvent{TextDelta: resp.Text}
		}
		ch <- core.ModelStreamEvent{Response: resp}
		close(ch)
		out = ch
		return usage, false, nil
	})
	return out, err
}

// trackStream forwards events and records token usage when the final
// response arrives. It ends the attempt's llm span (from ctx) when the stream
// finishes, with the full stream latency, time to first token and usage.
func (rm *RoutedModel) trackStream(ctx context.Context, provider string, costPer1K float64, events <-chan core.ModelStreamEvent) <-chan core.ModelStreamEvent {
	ch := make(chan core.ModelStreamEvent)
	span := trace.FromContext(ctx)
	start := time.Now()
	go func() {
		var streamErr error
		first := true
		defer close(ch)
		finish := func() {
			if span != nil {
				span.SetAttr(trace.AttrLatencyMs, float64(time.Since(start).Microseconds())/1000)
				span.End(streamErr)
				span = nil
			}
		}
		defer finish()
		for {
			var ev core.ModelStreamEvent
			select {
			case <-ctx.Done():
				streamErr = ctx.Err()
				return
			case item, ok := <-events:
				if !ok {
					streamErr = ctx.Err()
					if streamErr == nil {
						streamErr = errors.New("gateway: stream ended without a final response")
					}
					return
				}
				ev = item
			}
			if first && (ev.TextDelta != "" || ev.Response != nil) {
				first = false
				span.SetAttr("ttft_ms", float64(time.Since(start).Microseconds())/1000)
			}
			if ev.Err != nil {
				streamErr = ev.Err
			}
			if ev.Response != nil {
				if span != nil {
					recordAttemptUsage(span, ev.Response.Usage, costPer1K)
					setResponse(ctx, ev.Response)
				}
				g := rm.gateway
				g.mu.Lock()
				st := g.stats[provider]
				if st == nil {
					st = &ProviderStats{}
					g.stats[provider] = st
				}
				g.addTokensLocked(provider, st, ev.Response.Usage.AccountedTokens())
				g.mu.Unlock()
			}
			// Wait can return immediately after this send, before the provider
			// closes its channel. Make terminal usage and status visible first.
			terminal := ev.Response != nil || ev.Err != nil
			if terminal {
				finish()
			}
			select {
			case ch <- ev:
				if terminal {
					return
				}
			case <-ctx.Done():
				streamErr = ctx.Err()
				return
			}
		}
	}()
	return ch
}

func textToEvents(ctx context.Context, chunks <-chan string) <-chan core.ModelStreamEvent {
	ch := make(chan core.ModelStreamEvent)
	go func() {
		defer close(ch)
		var sb strings.Builder
		for c := range chunks {
			sb.WriteString(c)
			select {
			case ch <- core.ModelStreamEvent{TextDelta: c}:
			case <-ctx.Done():
				for range chunks {
				}
				return
			}
		}
		final := core.ModelStreamEvent{Response: &core.ModelResponse{Text: sb.String(), FinishReason: "stop"}}
		if err := ctx.Err(); err != nil {
			final = core.ModelStreamEvent{Err: err}
		}
		select {
		case ch <- final:
		case <-ctx.Done():
		}
	}()
	return ch
}

func callOptionsToOptions(o core.CallOptions) []core.Option {
	return []core.Option{func(dst *core.CallOptions) { *dst = o }}
}

func generateWithClient(ctx context.Context, client core.LLM, req core.ModelRequest) (*core.ModelResponse, core.Usage, error) {
	if tLLM, ok := client.(core.ToolLLM); ok {
		res, err := tLLM.GenerateWithTools(ctx, req)
		if err != nil {
			return nil, core.Usage{}, err
		}
		return res, res.Usage, nil
	}

	msgs := make([]core.Message, 0, len(req.Messages)+1)
	if req.System != "" {
		msgs = append(msgs, core.Message{Role: core.RoleSystem, Content: req.System})
	}
	for _, m := range req.Messages {
		msgs = append(msgs, core.Message{Role: m.Role, Content: m.Content})
	}
	text, err := client.GenerateChat(ctx, msgs, callOptionsToOptions(req.Options)...)
	if err != nil {
		return nil, core.Usage{}, err
	}
	return &core.ModelResponse{Text: text, FinishReason: "stop"}, core.Usage{}, nil
}

// GenerateWithTools implements core.ToolLLM.
func (rm *RoutedModel) GenerateWithTools(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	var out *core.ModelResponse
	err := rm.executeWithFailover(ctx, opChat, req, func(ctx context.Context, tgt target, pc *ProviderConfig) (core.Usage, bool, error) {
		client, err := rm.chatClient(tgt, pc)
		if err != nil {
			return core.Usage{}, false, err
		}
		res, usage, err := generateWithClient(ctx, client, req)
		if err != nil {
			return core.Usage{}, false, err
		}
		setResponse(ctx, res)
		out = res
		return usage, false, nil
	})
	return out, err
}

// ============ Embeddings ============

func (rm *RoutedModel) embedClient(tgt target, pc *ProviderConfig) (core.Embedder, error) {
	if pc.EmbedderFactory != nil {
		if e := pc.EmbedderFactory(tgt.model, tgt.apiKey); e != nil {
			return e, nil
		}
	}
	if pc.Factory != nil {
		if e, ok := pc.Factory(tgt.model, tgt.apiKey).(core.Embedder); ok {
			return e, nil
		}
	}
	return nil, errUnsupported
}

// EmbedWithUsage implements core.UsageEmbedder with failover across
// providers that support embeddings. For a RoutedModel from Gateway.Model,
// each provider's default embedding model is used unless the model spec itself names
// an embedding model.
func (rm *RoutedModel) EmbedWithUsage(ctx context.Context, req core.EmbeddingRequest) (*core.EmbeddingResponse, error) {
	var out *core.EmbeddingResponse
	err := rm.executeWithFailover(ctx, opEmbed, map[string]any{"texts": len(req.Texts), "query": req.Query}, func(ctx context.Context, tgt target, pc *ProviderConfig) (core.Usage, bool, error) {
		emb, err := rm.embedClient(tgt, pc)
		if err != nil {
			return core.Usage{}, false, err
		}
		if ue, ok := emb.(core.UsageEmbedder); ok {
			res, err := ue.EmbedWithUsage(ctx, req)
			if err != nil {
				return core.Usage{}, false, err
			}
			if res.Model == "" {
				res.Model = tgt.model
			}
			res.Provider = tgt.provider
			out = res
			return res.Usage, false, nil
		}
		var vecs [][]float32
		if req.Query && len(req.Texts) == 1 {
			v, err := emb.EmbedQuery(ctx, req.Texts[0])
			if err != nil {
				return core.Usage{}, false, err
			}
			vecs = [][]float32{v}
		} else {
			vecs, err = emb.Embed(ctx, req.Texts)
			if err != nil {
				return core.Usage{}, false, err
			}
		}
		out = &core.EmbeddingResponse{Embeddings: vecs, Model: tgt.model, Provider: tgt.provider}
		return core.Usage{}, false, nil
	})
	return out, err
}

// Embed implements core.Embedder.
func (rm *RoutedModel) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	res, err := rm.EmbedWithUsage(ctx, core.EmbeddingRequest{Texts: texts})
	if err != nil {
		return nil, err
	}
	return res.Embeddings, nil
}

// EmbedQuery implements core.Embedder.
func (rm *RoutedModel) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	res, err := rm.EmbedWithUsage(ctx, core.EmbeddingRequest{Texts: []string{query}, Query: true})
	if err != nil {
		return nil, err
	}
	if len(res.Embeddings) == 0 {
		return nil, fmt.Errorf("gateway: no embedding returned")
	}
	return res.Embeddings[0], nil
}

type routeError struct {
	message string
	cause   error
}

func (e *routeError) Error() string { return e.message }
func (e *routeError) Unwrap() error { return e.cause }

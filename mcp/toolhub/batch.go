package toolhub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// BatchCall is one tool invocation inside a batch.
type BatchCall struct {
	// ID names the call so other calls can reference its output. Defaults to "c1", "c2", ...
	ID string `json:"id,omitempty"`
	// Tool is the qualified tool name.
	Tool string `json:"tool"`
	// Args are the tool arguments. Two reference forms pull values from earlier
	// calls' (unprojected) outputs:
	//   - a value that is exactly {"$ref": "<id>.<path>"} is replaced by the referenced value;
	//   - "${<id>.<path>}" inside a string is replaced by the value's text.
	// Paths use dots, numeric indexes and "*" for every array element: "search.items.0.id".
	Args json.RawMessage `json:"args,omitempty"`
	// Select projects the output down to these paths, returning only what the
	// model needs. One path returns the bare value; several return an object
	// keyed by path.
	Select []string `json:"select,omitempty"`
}

// BatchRequest runs several tool calls in one round trip.
type BatchRequest struct {
	Calls []BatchCall `json:"calls"`
	// Concurrency caps parallel calls. Defaults to the hub's DefaultConcurrency.
	Concurrency int `json:"concurrency,omitempty"`
	// MaxOutputBytes caps each returned output after projection; larger outputs
	// are shrunk (long strings and arrays trimmed) and marked Truncated.
	MaxOutputBytes int `json:"max_output_bytes,omitempty"`
	// StopOnError skips calls that haven't started once any call fails.
	StopOnError bool `json:"stop_on_error,omitempty"`
	// Return limits which call IDs appear in the result (intermediate steps
	// still run). Empty returns all.
	Return []string `json:"return,omitempty"`
}

// CallResult is the outcome of one call in a batch.
type CallResult struct {
	ID         string          `json:"id"`
	Tool       string          `json:"tool"`
	OK         bool            `json:"ok"`
	Output     json.RawMessage `json:"output,omitempty"`
	Error      string          `json:"error,omitempty"`
	Skipped    bool            `json:"skipped,omitempty"`
	Truncated  bool            `json:"truncated,omitempty"`
	DurationMs int64           `json:"duration_ms"`
}

// BatchResult holds results in request order.
type BatchResult struct {
	Results    []CallResult `json:"results"`
	DurationMs int64        `json:"duration_ms"`
}

// CallFunc executes one qualified tool call.
type CallFunc func(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error)

var (
	idPattern       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)
	interpolatePatt = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_-]*)((?:\.[^}]+)?)\}`)
)

// RunBatch executes a batch with an arbitrary call function. Hub.Batch uses it;
// it's exported for custom APIs that want the same semantics.
func RunBatch(ctx context.Context, call CallFunc, req BatchRequest, limits Limits) (*BatchResult, error) {
	return runBatch(ctx, call, req, limits)
}

type batchNode struct {
	call   BatchCall
	args   any // decoded args (may contain refs)
	deps   []string
	result CallResult
	raw    any // decoded full output, for references
	done   chan struct{}
}

func runBatch(ctx context.Context, call CallFunc, req BatchRequest, limits Limits) (res *BatchResult, err error) {
	ctx, span := startBatchSpan(ctx, req, false)
	defer func() { endBatchSpan(span, res, err) }()
	return runBatchInner(ctx, call, req, limits)
}

func runBatchInner(ctx context.Context, call CallFunc, req BatchRequest, limits Limits) (*BatchResult, error) {
	started := time.Now()
	if len(req.Calls) == 0 {
		return &BatchResult{Results: []CallResult{}}, nil
	}
	if limits.MaxCallsPerBatch > 0 && len(req.Calls) > limits.MaxCallsPerBatch {
		return nil, fmt.Errorf("toolhub: batch has %d calls, limit is %d", len(req.Calls), limits.MaxCallsPerBatch)
	}
	concurrency := req.Concurrency
	if concurrency <= 0 {
		concurrency = limits.DefaultConcurrency
	}
	if concurrency <= 0 {
		concurrency = 8
	}
	maxBytes := req.MaxOutputBytes
	if maxBytes <= 0 {
		maxBytes = limits.DefaultMaxOutputBytes
	}

	nodes, order, err := planBatch(req.Calls)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sem := make(chan struct{}, concurrency)
	var failed sync.Once
	var wg sync.WaitGroup

	for _, id := range order {
		n := nodes[id]
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(n.done)
			n.result = CallResult{ID: n.call.ID, Tool: n.call.Tool}

			for _, dep := range n.deps {
				d := nodes[dep]
				select {
				case <-d.done:
				case <-ctx.Done():
					n.result.Skipped, n.result.Error = true, "cancelled"
					return
				}
				if !d.result.OK {
					n.result.Skipped = true
					n.result.Error = fmt.Sprintf("dependency %q did not succeed", dep)
					return
				}
			}

			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				n.result.Skipped, n.result.Error = true, "cancelled"
				return
			}
			defer func() { <-sem }()

			args, err := resolveRefs(n.args, nodes)
			if err == nil {
				var encoded []byte
				encoded, err = json.Marshal(args)
				if err == nil {
					t0 := time.Now()
					var out json.RawMessage
					out, err = call(ctx, n.call.Tool, encoded)
					n.result.DurationMs = time.Since(t0).Milliseconds()
					if err == nil {
						n.finish(out, maxBytes)
						return
					}
				}
			}
			n.result.Error = err.Error()
			if req.StopOnError {
				failed.Do(cancel)
			}
		}()
	}
	wg.Wait()

	keep := map[string]bool{}
	for _, id := range req.Return {
		keep[id] = true
	}
	res := &BatchResult{DurationMs: time.Since(started).Milliseconds()}
	for _, id := range order {
		if len(keep) == 0 || keep[id] {
			res.Results = append(res.Results, nodes[id].result)
		}
	}
	return res, nil
}

func (n *batchNode) finish(out json.RawMessage, maxBytes int) {
	var decoded any
	if len(out) == 0 {
		decoded = nil
	} else if err := json.Unmarshal(out, &decoded); err != nil {
		decoded = string(out)
	}
	n.raw = decoded
	n.result.OK = true

	projected := decoded
	if len(n.call.Select) == 1 {
		projected = Extract(decoded, n.call.Select[0])
	} else if len(n.call.Select) > 1 {
		m := make(map[string]any, len(n.call.Select))
		for _, p := range n.call.Select {
			m[p] = Extract(decoded, p)
		}
		projected = m
	}
	encoded, truncated := Shrink(projected, maxBytes)
	n.result.Output, n.result.Truncated = encoded, truncated
}

func planBatch(calls []BatchCall) (map[string]*batchNode, []string, error) {
	nodes := make(map[string]*batchNode, len(calls))
	order := make([]string, 0, len(calls))
	for i, c := range calls {
		if c.ID == "" {
			c.ID = "c" + strconv.Itoa(i+1)
		}
		if !idPattern.MatchString(c.ID) {
			return nil, nil, fmt.Errorf("toolhub: invalid call id %q", c.ID)
		}
		if _, dup := nodes[c.ID]; dup {
			return nil, nil, fmt.Errorf("toolhub: duplicate call id %q", c.ID)
		}
		if c.Tool == "" {
			return nil, nil, fmt.Errorf("toolhub: call %q has no tool", c.ID)
		}
		var args any = map[string]any{}
		if len(c.Args) > 0 && string(c.Args) != "null" {
			if err := json.Unmarshal(c.Args, &args); err != nil {
				return nil, nil, fmt.Errorf("toolhub: call %q: invalid args: %w", c.ID, err)
			}
		}
		nodes[c.ID] = &batchNode{call: c, args: args, done: make(chan struct{})}
		order = append(order, c.ID)
	}
	for _, id := range order {
		n := nodes[id]
		seen := map[string]bool{}
		for _, dep := range collectRefs(n.args) {
			if dep == id {
				return nil, nil, fmt.Errorf("toolhub: call %q references itself", id)
			}
			if _, ok := nodes[dep]; !ok {
				return nil, nil, fmt.Errorf("toolhub: call %q references unknown call %q", id, dep)
			}
			if !seen[dep] {
				seen[dep] = true
				n.deps = append(n.deps, dep)
			}
		}
	}
	if err := checkCycles(nodes, order); err != nil {
		return nil, nil, err
	}
	return nodes, order, nil
}

func checkCycles(nodes map[string]*batchNode, order []string) error {
	const (
		unvisited = iota
		visiting
		visited
	)
	state := make(map[string]int, len(nodes))
	var visit func(id string, path []string) error
	visit = func(id string, path []string) error {
		switch state[id] {
		case visiting:
			return fmt.Errorf("toolhub: reference cycle: %s", strings.Join(append(path, id), " → "))
		case visited:
			return nil
		}
		state[id] = visiting
		for _, d := range nodes[id].deps {
			if err := visit(d, append(path, id)); err != nil {
				return err
			}
		}
		state[id] = visited
		return nil
	}
	for _, id := range order {
		if err := visit(id, nil); err != nil {
			return err
		}
	}
	return nil
}

/* ───────────────────────── references ───────────────────────── */

func refTarget(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 1 {
		return "", false
	}
	s, ok := m["$ref"].(string)
	return s, ok
}

func collectRefs(v any) []string {
	var out []string
	var walk func(any)
	walk = func(v any) {
		if ref, ok := refTarget(v); ok {
			id, _, _ := strings.Cut(ref, ".")
			out = append(out, id)
			return
		}
		switch t := v.(type) {
		case map[string]any:
			for _, x := range t {
				walk(x)
			}
		case []any:
			for _, x := range t {
				walk(x)
			}
		case string:
			for _, m := range interpolatePatt.FindAllStringSubmatch(t, -1) {
				out = append(out, m[1])
			}
		}
	}
	walk(v)
	return out
}

func resolveRefs(v any, nodes map[string]*batchNode) (any, error) {
	lookup := func(ref string) (any, error) {
		id, path, _ := strings.Cut(ref, ".")
		n, ok := nodes[id]
		if !ok {
			return nil, fmt.Errorf("unknown reference %q", ref)
		}
		return Extract(n.raw, path), nil
	}
	if ref, ok := refTarget(v); ok {
		return lookup(ref)
	}
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			r, err := resolveRefs(x, nodes)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			r, err := resolveRefs(x, nodes)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	case string:
		var resolveErr error
		replaced := interpolatePatt.ReplaceAllStringFunc(t, func(match string) string {
			m := interpolatePatt.FindStringSubmatch(match)
			val, err := lookup(m[1] + m[2])
			if err != nil {
				resolveErr = err
				return match
			}
			if s, ok := val.(string); ok {
				return s
			}
			b, _ := json.Marshal(val)
			return string(b)
		})
		return replaced, resolveErr
	}
	return v, nil
}

/* ───────────────────────── paths & projection ───────────────────────── */

// Extract reads a dot path from decoded JSON. Segments are object keys,
// numeric array indexes, or "*" to map over every array element. An empty path
// returns v unchanged; missing values return nil.
func Extract(v any, path string) any {
	path = strings.TrimPrefix(strings.TrimSpace(path), ".")
	if path == "" {
		return v
	}
	seg, rest, _ := strings.Cut(path, ".")
	switch t := v.(type) {
	case map[string]any:
		if seg == "*" {
			out := make([]any, 0, len(t))
			for _, x := range t {
				out = append(out, Extract(x, rest))
			}
			return out
		}
		return Extract(t[seg], rest)
	case []any:
		if seg == "*" {
			out := make([]any, len(t))
			for i, x := range t {
				out[i] = Extract(x, rest)
			}
			return out
		}
		if seg == "length" {
			return len(t)
		}
		i, err := strconv.Atoi(seg)
		if err != nil {
			return nil
		}
		if i < 0 {
			i += len(t)
		}
		if i < 0 || i >= len(t) {
			return nil
		}
		return Extract(t[i], rest)
	}
	return nil
}

// Shrink encodes v as JSON no larger than maxBytes (approximately), trimming
// long strings and arrays progressively. It reports whether anything was cut.
func Shrink(v any, maxBytes int) (json.RawMessage, bool) {
	b, err := json.Marshal(v)
	if err != nil {
		b, _ = json.Marshal(fmt.Sprint(v))
	}
	if maxBytes <= 0 || len(b) <= maxBytes {
		return b, false
	}
	strLimit, arrLimit := 2000, 100
	for i := 0; i < 12; i++ {
		trimmed := trim(v, strLimit, arrLimit)
		b, _ = json.Marshal(trimmed)
		if len(b) <= maxBytes {
			return b, true
		}
		strLimit = max(strLimit/2, 40)
		arrLimit = max(arrLimit/2, 1)
	}
	// Last resort: a truncated JSON string preview.
	preview := string(b)
	if len(preview) > maxBytes-64 && maxBytes > 64 {
		preview = preview[:maxBytes-64]
	}
	b, _ = json.Marshal(map[string]any{"truncated_preview": preview})
	return b, true
}

func trim(v any, strLimit, arrLimit int) any {
	switch t := v.(type) {
	case string:
		if len(t) > strLimit {
			return t[:strLimit] + fmt.Sprintf("…[%d more chars]", len(t)-strLimit)
		}
		return t
	case []any:
		n := len(t)
		if n > arrLimit {
			out := make([]any, 0, arrLimit+1)
			for _, x := range t[:arrLimit] {
				out = append(out, trim(x, strLimit, arrLimit))
			}
			return append(out, fmt.Sprintf("…[%d more items]", n-arrLimit))
		}
		out := make([]any, n)
		for i, x := range t {
			out[i] = trim(x, strLimit, arrLimit)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = trim(x, strLimit, arrLimit)
		}
		return out
	}
	return v
}

// errorsAs is a tiny helper used by HTTP status mapping.
func isNotFound(err error) bool { return errors.Is(err, ErrToolNotFound) }

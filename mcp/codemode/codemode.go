// Package codemode runs model-written JavaScript against a tool API.
//
// Instead of one model round trip per tool call, the model writes a short
// script that calls tools (in parallel where possible), filters and joins the
// results, and returns only the final answer. Intermediate data never enters
// the model's context, which is where most of the token savings come from.
//
// Scripts run in an isolated goja VM: no filesystem, network, timers or
// modules, only the tool API, a call budget and a wall-clock timeout.
//
// Inside a script:
//
//	const issues = await tools.github.search_issues({ q: "is:open label:bug" });
//	const [a, b] = await parallel([
//	  { tool: "github.get_issue", args: { id: issues[0].id } },
//	  { tool: "slack.history", args: { channel: "eng" }, select: ["messages.*.text"] },
//	]);
//	console.log("found", issues.length);
//	return { top: a.title, mentions: b.length };
//
// Globals: tools.<source>.<tool>(args), call(name, args), parallel(calls),
// parallelSettled(calls), search(query, limit), describe(name), console.log.
package codemode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dop251/goja"

	"github.com/nuulabhq/goforest/mcp/toolhub"
)

// Options bound every script execution.
type Options struct {
	DefaultTimeout time.Duration // default 15s
	MaxTimeout     time.Duration // upper bound for a caller-supplied timeout; default 60s
	MaxCalls       int           // tool calls per script; default 50
	MaxOutputBytes int           // size of the returned result; default 8192
	MaxConcurrency int           // parallel() fan-out; default 8
	MaxCodeBytes   int           // script size; default 64 KiB
	MaxLogLines    int           // console.log lines kept; default 50
}

func (o Options) withDefaults() Options {
	if o.DefaultTimeout <= 0 {
		o.DefaultTimeout = 15 * time.Second
	}
	if o.MaxTimeout <= 0 {
		o.MaxTimeout = 60 * time.Second
	}
	if o.MaxCalls <= 0 {
		o.MaxCalls = 50
	}
	if o.MaxOutputBytes <= 0 {
		o.MaxOutputBytes = 8192
	}
	if o.MaxConcurrency <= 0 {
		o.MaxConcurrency = 8
	}
	if o.MaxCodeBytes <= 0 {
		o.MaxCodeBytes = 64 << 10
	}
	if o.MaxLogLines <= 0 {
		o.MaxLogLines = 50
	}
	return o
}

// Runtime executes scripts against a tool API. It is safe for concurrent use;
// every Run gets a fresh VM.
type Runtime struct {
	api  toolhub.API
	opts Options
}

var _ toolhub.Runner = (*Runtime)(nil)

// New creates a code-mode runtime backed by api (a *toolhub.Hub or a remote *toolhub.Client).
func New(api toolhub.API, opts Options) *Runtime {
	return &Runtime{api: api, opts: opts.withDefaults()}
}

// ErrBudgetExceeded is reported when a script makes more tool calls than allowed.
var ErrBudgetExceeded = errors.New("codemode: tool call budget exceeded")

type interruptReason struct{ msg string }

// Run executes code. See RunWithArgs.
func (r *Runtime) Run(ctx context.Context, code string, o toolhub.RunOptions) (*toolhub.RunResult, error) {
	return r.RunWithArgs(ctx, code, nil, o)
}

// RunWithArgs executes code with a global `args` bound to the decoded JSON
// value (used by script tools). Script failures (syntax errors, thrown exceptions,
// timeouts) are reported in RunResult.Error, not as a Go error; a Go error
// means the request itself was invalid.
func (r *Runtime) RunWithArgs(ctx context.Context, code string, args json.RawMessage, o toolhub.RunOptions) (*toolhub.RunResult, error) {
	if strings.TrimSpace(code) == "" {
		return nil, errors.New("codemode: empty script")
	}
	if len(code) > r.opts.MaxCodeBytes {
		return nil, fmt.Errorf("codemode: script is %d bytes, limit is %d", len(code), r.opts.MaxCodeBytes)
	}
	timeout := r.opts.DefaultTimeout
	if o.TimeoutMs > 0 {
		timeout = min(time.Duration(o.TimeoutMs)*time.Millisecond, r.opts.MaxTimeout)
	}
	maxCalls := r.opts.MaxCalls
	if o.MaxCalls > 0 {
		maxCalls = min(o.MaxCalls, r.opts.MaxCalls)
	}
	maxOut := r.opts.MaxOutputBytes
	if o.MaxOutputBytes > 0 {
		maxOut = min(o.MaxOutputBytes, r.opts.MaxOutputBytes*4)
	}

	ctx, span := startRunSpan(ctx, code, args, timeout, maxCalls)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	started := time.Now()
	s := &session{rt: r, ctx: ctx, vm: goja.New(), maxCalls: int64(maxCalls)}
	s.vm.SetFieldNameMapper(goja.TagFieldNameMapper("json", true))

	stop := context.AfterFunc(ctx, func() {
		reason := "script timed out after " + timeout.String()
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = "script cancelled"
		}
		s.vm.Interrupt(interruptReason{reason})
	})
	defer stop()

	res := &toolhub.RunResult{}
	defer func() { endRunSpan(span, res) }()
	value, runErr := s.execute(code, args)
	res.DurationMs = time.Since(started).Milliseconds()
	res.Calls = int(s.calls.Load())
	res.Logs = s.logs
	if runErr != nil {
		res.Error = describeErr(runErr)
		return res, nil
	}
	res.Result, res.Truncated = toolhub.Shrink(value, maxOut)
	return res, nil
}

type session struct {
	rt       *Runtime
	ctx      context.Context
	vm       *goja.Runtime
	calls    atomic.Int64
	maxCalls int64
	logs     []string
	mu       sync.Mutex
}

func (s *session) execute(code string, args json.RawMessage) (any, error) {
	if err := s.install(); err != nil {
		return nil, err
	}
	if err := s.vm.Set("args", s.vm.ToValue(decode(args))); err != nil {
		return nil, err
	}
	// Async wrapper: scripts may `return` and `await` (tool calls are synchronous,
	// so awaits resolve within this run).
	v, err := s.vm.RunString("(async () => {\n" + code + "\n})()")
	if err != nil {
		return nil, err
	}
	p, ok := v.Export().(*goja.Promise)
	if !ok {
		return v.Export(), nil
	}
	switch p.State() {
	case goja.PromiseStateFulfilled:
		return p.Result().Export(), nil
	case goja.PromiseStateRejected:
		return nil, &scriptError{value: p.Result()}
	default:
		return nil, errors.New("script did not finish (awaited something that never resolves)")
	}
}

type scriptError struct{ value goja.Value }

func (e *scriptError) Error() string {
	if e.value == nil {
		return "script threw"
	}
	if obj, ok := e.value.(*goja.Object); ok {
		if msg := obj.Get("message"); msg != nil && !goja.IsUndefined(msg) {
			name := "Error"
			if n := obj.Get("name"); n != nil && !goja.IsUndefined(n) {
				name = n.String()
			}
			return name + ": " + msg.String()
		}
	}
	return e.value.String()
}

func describeErr(err error) string {
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) {
		if r, ok := interrupted.Value().(interruptReason); ok {
			return r.msg
		}
	}
	var ex *goja.Exception
	if errors.As(err, &ex) {
		return strings.TrimSpace(ex.Error())
	}
	return err.Error()
}

/* ───────────────────────── globals ───────────────────────── */

func (s *session) install() error {
	vm := s.vm

	console := vm.NewObject()
	logFn := func(call goja.FunctionCall) goja.Value {
		parts := make([]string, len(call.Arguments))
		for i, a := range call.Arguments {
			parts[i] = stringify(a)
		}
		s.mu.Lock()
		if len(s.logs) < s.rt.opts.MaxLogLines {
			s.logs = append(s.logs, strings.Join(parts, " "))
		}
		s.mu.Unlock()
		return goja.Undefined()
	}
	for _, name := range []string{"log", "info", "warn", "error", "debug"} {
		_ = console.Set(name, logFn)
	}
	if err := vm.Set("console", console); err != nil {
		return err
	}

	if err := vm.Set("call", func(name string, args goja.Value) goja.Value {
		return s.toJS(s.callOne(name, args))
	}); err != nil {
		return err
	}
	if err := vm.Set("parallel", func(calls goja.Value) goja.Value {
		results := s.parallel(calls)
		out := make([]any, len(results))
		for i, r := range results {
			if !r.OK {
				panic(vm.NewGoError(fmt.Errorf("parallel call %d (%s) failed: %s", i, r.Tool, r.Error)))
			}
			out[i] = decode(r.Output)
		}
		return vm.ToValue(out)
	}); err != nil {
		return err
	}
	if err := vm.Set("parallelSettled", func(calls goja.Value) goja.Value {
		results := s.parallel(calls)
		out := make([]any, len(results))
		for i, r := range results {
			if r.OK {
				out[i] = map[string]any{"ok": true, "value": decode(r.Output)}
			} else {
				out[i] = map[string]any{"ok": false, "error": r.Error}
			}
		}
		return vm.ToValue(out)
	}); err != nil {
		return err
	}
	if err := vm.Set("search", func(query string, limit int) goja.Value {
		res, err := s.rt.api.Search(s.ctx, query, limit)
		if err != nil && len(res) == 0 {
			panic(vm.NewGoError(err))
		}
		return s.toJS(res, nil)
	}); err != nil {
		return err
	}
	if err := vm.Set("describe", func(name string) goja.Value {
		res, err := s.rt.api.Describe(s.ctx, name)
		if err != nil || len(res) == 0 {
			panic(vm.NewGoError(fmt.Errorf("describe %q: %w", name, errOr(err, toolhub.ErrToolNotFound))))
		}
		var schema any
		_ = json.Unmarshal(res[0].InputSchema, &schema)
		return vm.ToValue(map[string]any{"name": res[0].Name, "description": res[0].Description, "input_schema": schema})
	}); err != nil {
		return err
	}
	return s.installNamespaces()
}

// installNamespaces builds tools.<source>.<tool>(args) callables.
func (s *session) installNamespaces() error {
	vm := s.vm
	root := vm.NewObject()
	summaries, err := s.rt.api.Search(s.ctx, "", 1000)
	if err != nil && len(summaries) == 0 {
		return fmt.Errorf("codemode: list tools: %w", err)
	}
	namespaces := map[string]*goja.Object{}
	for _, t := range summaries {
		source, tool, ok := strings.Cut(t.Name, toolhub.Separator)
		if !ok {
			continue
		}
		ns, exists := namespaces[source]
		if !exists {
			ns = vm.NewObject()
			namespaces[source] = ns
			if err := root.Set(source, ns); err != nil {
				return err
			}
		}
		qualified := t.Name
		if err := ns.Set(tool, func(args goja.Value) goja.Value {
			return s.toJS(s.callOne(qualified, args))
		}); err != nil {
			return err
		}
	}
	_ = root.Set("call", func(name string, args goja.Value) goja.Value {
		return s.toJS(s.callOne(name, args))
	})
	return vm.Set("tools", root)
}

func (s *session) spend(n int64) {
	if s.calls.Add(n) > s.maxCalls {
		panic(s.vm.NewGoError(fmt.Errorf("%w (limit %d)", ErrBudgetExceeded, s.maxCalls)))
	}
}

func (s *session) callOne(name string, args goja.Value) (any, error) {
	s.spend(1)
	raw, err := marshalArgs(args)
	if err != nil {
		return nil, err
	}
	out, err := s.rt.api.Call(s.ctx, name, raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return decode(out), nil
}

func (s *session) parallel(calls goja.Value) []toolhub.CallResult {
	var specs []toolhub.BatchCall
	exported := calls.Export()
	items, ok := exported.([]any)
	if !ok {
		panic(s.vm.NewTypeError("parallel expects an array of {tool, args, select?}"))
	}
	for i, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			panic(s.vm.NewTypeError(fmt.Sprintf("parallel item %d must be an object", i)))
		}
		tool, _ := m["tool"].(string)
		if tool == "" {
			panic(s.vm.NewTypeError(fmt.Sprintf("parallel item %d is missing \"tool\"", i)))
		}
		args, _ := json.Marshal(m["args"])
		spec := toolhub.BatchCall{Tool: tool, Args: args}
		if sel, ok := m["select"].([]any); ok {
			for _, p := range sel {
				if ps, ok := p.(string); ok {
					spec.Select = append(spec.Select, ps)
				}
			}
		}
		specs = append(specs, spec)
	}
	s.spend(int64(len(specs)))
	// Full outputs inside the VM: truncation applies only to the script's final result.
	res, err := s.rt.api.Batch(s.ctx, toolhub.BatchRequest{
		Calls:          specs,
		Concurrency:    s.rt.opts.MaxConcurrency,
		MaxOutputBytes: 1 << 30,
	})
	if err != nil {
		panic(s.vm.NewGoError(err))
	}
	return res.Results
}

func (s *session) toJS(v any, err error) goja.Value {
	if err != nil {
		panic(s.vm.NewGoError(err))
	}
	return s.vm.ToValue(v)
}

func marshalArgs(v goja.Value) (json.RawMessage, error) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return json.RawMessage(`{}`), nil
	}
	b, err := json.Marshal(v.Export())
	if err != nil {
		return nil, fmt.Errorf("arguments are not JSON-serializable: %w", err)
	}
	return b, nil
}

func decode(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	return v
}

func stringify(v goja.Value) string {
	if v == nil || goja.IsUndefined(v) {
		return "undefined"
	}
	switch v.Export().(type) {
	case map[string]any, []any:
		b, err := json.Marshal(v.Export())
		if err == nil {
			return string(b)
		}
	}
	return v.String()
}

func errOr(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}

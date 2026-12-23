package codemode

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/mcp/toolhub"
)

func hub(t *testing.T) *toolhub.Hub {
	t.Helper()
	h := toolhub.New()
	err := h.Add(toolhub.FuncProvider("crm",
		toolhub.Func{Name: "customers", Description: "List customers", Handler: func(context.Context, json.RawMessage) (any, error) {
			return []map[string]any{{"id": "c1", "tier": "gold"}, {"id": "c2", "tier": "free"}, {"id": "c3", "tier": "gold"}}, nil
		}},
		toolhub.Func{Name: "orders", Description: "Orders for a customer", Handler: func(_ context.Context, args json.RawMessage) (any, error) {
			var in struct{ ID string }
			_ = json.Unmarshal(args, &in)
			time.Sleep(100 * time.Millisecond)
			return map[string]any{"customer": in.ID, "total": len(in.ID) * 10}, nil
		}},
		toolhub.Func{Name: "fail", Description: "Fails", Handler: func(context.Context, json.RawMessage) (any, error) {
			return nil, errors.New("upstream down")
		}},
	))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func run(t *testing.T, r *Runtime, code string, o toolhub.RunOptions) *toolhub.RunResult {
	t.Helper()
	res, err := r.Run(context.Background(), code, o)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

func TestScriptComposesToolsInParallel(t *testing.T) {
	r := New(hub(t), Options{})
	start := time.Now()
	res := run(t, r, `
		const customers = await tools.crm.customers();
		const gold = customers.filter(c => c.tier === "gold");
		const orders = await parallel(gold.map(c => ({ tool: "crm.orders", args: { id: c.id } })));
		console.log("gold customers:", gold.length);
		return { total: orders.reduce((s, o) => s + o.total, 0), ids: gold.map(c => c.id) };
	`, toolhub.RunOptions{})
	if res.Error != "" {
		t.Fatalf("script error: %s", res.Error)
	}
	if string(res.Result) != `{"ids":["c1","c3"],"total":40}` {
		t.Fatalf("result = %s", res.Result)
	}
	if res.Calls != 3 {
		t.Fatalf("calls = %d, want 3", res.Calls)
	}
	if time.Since(start) > 190*time.Millisecond {
		t.Fatalf("parallel orders took %v; expected concurrent execution", time.Since(start))
	}
	if len(res.Logs) != 1 || res.Logs[0] != "gold customers: 2" {
		t.Fatalf("logs = %v", res.Logs)
	}
}

func TestArgsSearchDescribeAndCall(t *testing.T) {
	r := New(hub(t), Options{})
	res, err := r.RunWithArgs(context.Background(), `
		const found = search("orders", 5);
		const d = describe(found[0].name);
		const o = call(found[0].name, { id: args.who });
		return [d.name, o.customer];
	`, json.RawMessage(`{"who":"zed"}`), toolhub.RunOptions{})
	if err != nil || res.Error != "" {
		t.Fatalf("%v %s", err, res.Error)
	}
	if string(res.Result) != `["crm.orders","zed"]` {
		t.Fatalf("result = %s", res.Result)
	}
}

func TestErrorsSurfaceAsResultErrors(t *testing.T) {
	r := New(hub(t), Options{MaxCalls: 3})
	cases := map[string]string{
		`await tools.crm.fail()`:  "upstream down",
		`throw new Error("nope")`: "nope",
		`return (`:                "SyntaxError",
		`for (let i = 0; i < 5; i++) await tools.crm.customers()`: "budget exceeded",
		`await parallel([{ tool: "crm.fail" }])`:                  "failed",
		`await parallel("x")`:                                     "expects an array",
	}
	for code, want := range cases {
		res := run(t, r, code, toolhub.RunOptions{})
		if !strings.Contains(res.Error, want) {
			t.Errorf("%q: error %q does not contain %q", code, res.Error, want)
		}
	}
	settled := run(t, r, `return (await parallelSettled([{ tool: "crm.fail" }, { tool: "crm.customers" }])).map(r => r.ok)`, toolhub.RunOptions{})
	if string(settled.Result) != `[false,true]` {
		t.Fatalf("parallelSettled = %s (%s)", settled.Result, settled.Error)
	}
}

func TestTimeoutInterruptsInfiniteLoop(t *testing.T) {
	r := New(hub(t), Options{})
	start := time.Now()
	res := run(t, r, `while (true) {}`, toolhub.RunOptions{TimeoutMs: 150})
	if !strings.Contains(res.Error, "timed out") {
		t.Fatalf("error = %q", res.Error)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("timeout not enforced promptly")
	}
}

func TestSandboxHasNoHostAccess(t *testing.T) {
	r := New(hub(t), Options{})
	res := run(t, r, `return [typeof require, typeof fetch, typeof process, typeof setTimeout]`, toolhub.RunOptions{})
	if string(res.Result) != `["undefined","undefined","undefined","undefined"]` {
		t.Fatalf("sandbox leaked host APIs: %s", res.Result)
	}
}

func TestResultIsTruncated(t *testing.T) {
	r := New(hub(t), Options{MaxOutputBytes: 200})
	res := run(t, r, `return "x".repeat(5000)`, toolhub.RunOptions{})
	if !res.Truncated || len(res.Result) > 300 {
		t.Fatalf("expected truncation, got %d bytes truncated=%v", len(res.Result), res.Truncated)
	}
}

func TestRejectsOversizedOrEmptyCode(t *testing.T) {
	r := New(hub(t), Options{MaxCodeBytes: 10})
	if _, err := r.Run(context.Background(), "   ", toolhub.RunOptions{}); err == nil {
		t.Error("empty script should be rejected")
	}
	if _, err := r.Run(context.Background(), "return 12345678901", toolhub.RunOptions{}); err == nil {
		t.Error("oversized script should be rejected")
	}
}

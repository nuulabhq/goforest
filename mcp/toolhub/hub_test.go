package toolhub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testHub(t *testing.T) (*Hub, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	h := New()
	err := h.Add(FuncProvider("crm",
		Func{
			Name:        "search_customers",
			Description: "Search customers by name. Returns matching customer records.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"},"limit":{"type":"integer"}},"required":["q"]}`),
			ReadOnly:    true,
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				calls.Add(1)
				var in struct{ Q string }
				_ = json.Unmarshal(args, &in)
				return map[string]any{"items": []any{
					map[string]any{"id": "cus_1", "name": in.Q + " Ltd", "notes": strings.Repeat("x", 5000)},
					map[string]any{"id": "cus_2", "name": in.Q + " Inc"},
				}}, nil
			},
		},
		Func{
			Name:        "get_orders",
			Description: "Get orders for a customer id.",
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				calls.Add(1)
				var in struct {
					CustomerID string `json:"customer_id"`
				}
				_ = json.Unmarshal(args, &in)
				if in.CustomerID == "" {
					return nil, errors.New("customer_id required")
				}
				return []any{map[string]any{"order": "o-1", "customer": in.CustomerID, "total": 42}}, nil
			},
		},
		Func{
			Name: "slow", Description: "Sleeps 150ms.",
			Handler: func(ctx context.Context, _ json.RawMessage) (any, error) {
				calls.Add(1)
				select {
				case <-time.After(150 * time.Millisecond):
					return "done", nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		},
		Func{
			Name: "fail", Description: "Always fails.",
			Handler: func(context.Context, json.RawMessage) (any, error) {
				calls.Add(1)
				return nil, errors.New("boom")
			},
		},
	))
	if err != nil {
		t.Fatal(err)
	}
	return h, &calls
}

func TestSearchRanksAndSummarizes(t *testing.T) {
	h, _ := testHub(t)
	res, err := h.Search(context.Background(), "customer orders", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) < 2 || res[0].Name != "crm.get_orders" {
		t.Fatalf("expected get_orders first, got %+v", res)
	}
	all, _ := h.Search(context.Background(), "", 0)
	if len(all) != 4 {
		t.Fatalf("empty query should list all 4 tools, got %d", len(all))
	}
	var search ToolSummary
	for _, s := range all {
		if s.Name == "crm.search_customers" {
			search = s
		}
	}
	if strings.Join(search.Args, ",") != "q*,limit" || !search.ReadOnly {
		t.Fatalf("summary args/read_only wrong: %+v", search)
	}
	if none, _ := h.Search(context.Background(), "kubernetes", 5); len(none) != 0 {
		t.Fatalf("unrelated query matched: %+v", none)
	}
}

func TestDescribeAndCall(t *testing.T) {
	h, _ := testHub(t)
	d, err := h.Describe(context.Background(), "crm.search_customers")
	if err != nil || len(d) != 1 || !strings.Contains(string(d[0].InputSchema), `"q"`) {
		t.Fatalf("describe: %v %+v", err, d)
	}
	if _, err := h.Describe(context.Background(), "crm.nope"); !errors.Is(err, ErrToolNotFound) {
		t.Fatalf("want ErrToolNotFound, got %v", err)
	}
	if _, err := h.Call(context.Background(), "nosource", nil); !errors.Is(err, ErrToolNotFound) {
		t.Fatalf("want ErrToolNotFound for unqualified name, got %v", err)
	}
	out, err := h.Call(context.Background(), "crm.get_orders", json.RawMessage(`{"customer_id":"c9"}`))
	if err != nil || !strings.Contains(string(out), `"c9"`) {
		t.Fatalf("call: %v %s", err, out)
	}
}

func TestBatchParallelRefsSelectReturn(t *testing.T) {
	h, calls := testHub(t)
	start := time.Now()
	res, err := h.Batch(context.Background(), BatchRequest{
		Calls: []BatchCall{
			{ID: "s1", Tool: "crm.slow"},
			{ID: "s2", Tool: "crm.slow"},
			{ID: "find", Tool: "crm.search_customers", Args: json.RawMessage(`{"q":"Acme"}`)},
			{ID: "orders", Tool: "crm.get_orders", Args: json.RawMessage(`{"customer_id":{"$ref":"find.items.0.id"}}`), Select: []string{"0.total"}},
			{ID: "label", Tool: "crm.get_orders", Args: json.RawMessage(`{"customer_id":"for ${find.items.1.name}"}`), Select: []string{"*.customer"}},
		},
		Return: []string{"s1", "orders", "label"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 280*time.Millisecond {
		t.Fatalf("slow calls didn't run in parallel: %v", elapsed)
	}
	if calls.Load() != 5 {
		t.Fatalf("all 5 calls should run even when hidden, got %d", calls.Load())
	}
	if len(res.Results) != 3 {
		t.Fatalf("return filter: got %d results", len(res.Results))
	}
	byID := map[string]CallResult{}
	for _, r := range res.Results {
		byID[r.ID] = r
	}
	if string(byID["orders"].Output) != "42" {
		t.Fatalf("$ref + select: got %s (%s)", byID["orders"].Output, byID["orders"].Error)
	}
	if string(byID["label"].Output) != `["for Acme Inc"]` {
		t.Fatalf("interpolation: got %s", byID["label"].Output)
	}
}

func TestBatchDependencyFailureAndStopOnError(t *testing.T) {
	h, _ := testHub(t)
	res, err := h.Batch(context.Background(), BatchRequest{Calls: []BatchCall{
		{ID: "a", Tool: "crm.fail"},
		{ID: "b", Tool: "crm.get_orders", Args: json.RawMessage(`{"customer_id":{"$ref":"a.id"}}`)},
		{ID: "c", Tool: "crm.get_orders", Args: json.RawMessage(`{"customer_id":"ok"}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if r := res.Results[0]; r.OK || r.Error != "boom" {
		t.Fatalf("a: %+v", r)
	}
	if r := res.Results[1]; !r.Skipped || !strings.Contains(r.Error, `"a"`) {
		t.Fatalf("b should be skipped: %+v", r)
	}
	if r := res.Results[2]; !r.OK {
		t.Fatalf("independent c should succeed: %+v", r)
	}

	// a fails immediately; stop_on_error cancels b, which is still in flight.
	res, _ = h.Batch(context.Background(), BatchRequest{StopOnError: true, Calls: []BatchCall{
		{ID: "a", Tool: "crm.fail"},
		{ID: "b", Tool: "crm.slow"},
	}})
	if r := res.Results[1]; r.OK {
		t.Fatalf("stop_on_error should cancel b: %+v", r)
	}
}

func TestBatchValidation(t *testing.T) {
	h, _ := testHub(t)
	cases := map[string][]BatchCall{
		"cycle":     {{ID: "a", Tool: "crm.slow", Args: json.RawMessage(`{"x":{"$ref":"b"}}`)}, {ID: "b", Tool: "crm.slow", Args: json.RawMessage(`{"x":"${a}"}`)}},
		"self":      {{ID: "a", Tool: "crm.slow", Args: json.RawMessage(`{"x":{"$ref":"a.y"}}`)}},
		"unknown":   {{ID: "a", Tool: "crm.slow", Args: json.RawMessage(`{"x":{"$ref":"zz.y"}}`)}},
		"duplicate": {{ID: "a", Tool: "crm.slow"}, {ID: "a", Tool: "crm.slow"}},
		"no tool":   {{ID: "a"}},
	}
	for name, calls := range cases {
		if _, err := h.Batch(context.Background(), BatchRequest{Calls: calls}); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	big := make([]BatchCall, 51)
	for i := range big {
		big[i] = BatchCall{Tool: "crm.slow"}
	}
	if _, err := h.Batch(context.Background(), BatchRequest{Calls: big}); err == nil {
		t.Error("expected batch size limit error")
	}
}

func TestShrinkTruncates(t *testing.T) {
	h, _ := testHub(t)
	res, _ := h.Batch(context.Background(), BatchRequest{MaxOutputBytes: 600, Calls: []BatchCall{
		{Tool: "crm.search_customers", Args: json.RawMessage(`{"q":"Acme"}`)},
	}})
	r := res.Results[0]
	if !r.Truncated || len(r.Output) > 700 || !json.Valid(r.Output) {
		t.Fatalf("expected valid truncated output ≤ ~600 bytes, got %d bytes truncated=%v", len(r.Output), r.Truncated)
	}
}

func TestExtract(t *testing.T) {
	var v any
	_ = json.Unmarshal([]byte(`{"a":[{"b":1},{"b":2}],"m":{"x":{"y":"z"}}}`), &v)
	cases := map[string]string{"a.1.b": "2", "a.*.b": "[1,2]", "a.-1.b": "2", "a.length": "2", "m.x.y": `"z"`, "nope.x": "null", "": `{"a":[{"b":1},{"b":2}],"m":{"x":{"y":"z"}}}`}
	for path, want := range cases {
		got, _ := json.Marshal(Extract(v, path))
		if string(got) != want {
			t.Errorf("Extract(%q) = %s, want %s", path, got, want)
		}
	}
}

func TestHTTPHandlerAndClient(t *testing.T) {
	h, _ := testHub(t)
	srv := httptest.NewServer(Handler(h, nil))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL}
	ctx := context.Background()

	found, err := c.Search(ctx, "orders", 5)
	if err != nil || len(found) == 0 || found[0].Name != "crm.get_orders" {
		t.Fatalf("remote search: %v %+v", err, found)
	}
	desc, err := c.Describe(ctx, "crm.search_customers")
	if err != nil || len(desc) != 1 {
		t.Fatalf("remote describe: %v", err)
	}
	if _, err := c.Describe(ctx, "crm.missing"); !errors.Is(err, ErrToolNotFound) {
		t.Fatalf("remote describe missing: %v", err)
	}
	out, err := c.Call(ctx, "crm.get_orders", json.RawMessage(`{"customer_id":"z"}`))
	if err != nil || !strings.Contains(string(out), `"z"`) {
		t.Fatalf("remote call: %v %s", err, out)
	}
	if _, err := c.Call(ctx, "crm.fail", nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("remote call error should carry message: %v", err)
	}
	res, err := c.Batch(ctx, BatchRequest{Calls: []BatchCall{{Tool: "crm.get_orders", Args: json.RawMessage(`{"customer_id":"q"}`)}}})
	if err != nil || !res.Results[0].OK {
		t.Fatalf("remote batch: %v %+v", err, res)
	}
	if _, err := c.Run(ctx, "return 1", RunOptions{}); err == nil || !strings.Contains(err.Error(), "501") {
		t.Fatalf("run without runner should be 501: %v", err)
	}
}

func TestProviderNamesValidated(t *testing.T) {
	h := New()
	if err := h.Add(FuncProvider("bad.name")); err == nil {
		t.Fatal("dotted provider names must be rejected")
	}
	_ = h.Add(FuncProvider("a"))
	if err := h.Add(FuncProvider("a")); err == nil {
		t.Fatal("duplicate provider must be rejected")
	}
	if !h.Remove("a") || h.Remove("a") {
		t.Fatal("remove semantics")
	}
}

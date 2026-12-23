package toolhub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nuulabhq/goforest/trace"
)

func TestTrace_CallBatchAndRemote(t *testing.T) {
	store := trace.NewMemoryStore(10)
	ctx, root := trace.Start(trace.WithRecorder(context.Background(), store), trace.KindTool, "agent tool")
	h, _ := testHub(t)

	if _, err := h.Call(ctx, "crm.search_customers", json.RawMessage(`{"q":"acme"}`)); err != nil {
		t.Fatal(err)
	}
	res, err := h.Batch(ctx, BatchRequest{Calls: []BatchCall{
		{ID: "s", Tool: "crm.search_customers", Args: json.RawMessage(`{"q":"x"}`)},
		{ID: "o", Tool: "crm.get_orders", Args: json.RawMessage(`{}`)}, // fails: customer_id required
		{ID: "d", Tool: "crm.get_orders", Args: json.RawMessage(`{"customer_id":{"$ref":"o.0"}}`)},
	}})
	if err != nil || len(res.Results) != 3 {
		t.Fatalf("batch: %v %+v", err, res)
	}

	// Remote client: the traceparent header reaches the server, whose own span
	// (behind trace.Middleware) continues the client's trace.
	trace.SetRecorder(store) // the server side records through the global recorder
	defer trace.SetRecorder(nil)
	srv := httptest.NewServer(trace.Middleware(http.StripPrefix("/api", Handler(h, nil))))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL + "/api"}
	if _, err := c.Call(ctx, "crm.get_orders", json.RawMessage(`{"customer_id":"c1"}`)); err != nil {
		t.Fatal(err)
	}
	root.End(nil)

	spans, _ := store.Trace(root.TraceID)
	byName := map[string][]trace.SpanData{}
	for _, s := range spans {
		byName[s.Name] = append(byName[s.Name], s)
	}
	direct := byName["crm.search_customers"][0]
	if direct.Kind != trace.KindTool || direct.ParentID != root.SpanID || direct.Attrs["source"] != "crm" ||
		direct.Attrs["args_bytes"] != 12 || direct.Attrs["output_bytes"].(int) < 5000 {
		t.Fatalf("call span = %+v", direct)
	}
	batch := byName["toolhub.batch"]
	if len(batch) != 1 || batch[0].Attrs["calls"] != 3 || batch[0].Attrs["ok"] != 1 || batch[0].Attrs["failed"] != 1 ||
		batch[0].Attrs["skipped"] != 1 || batch[0].Status != trace.StatusError || batch[0].Events[0].Name != "skipped" {
		t.Fatalf("batch span = %+v", batch)
	}
	var inBatch int
	for _, s := range spans {
		if s.ParentID == batch[0].SpanID && s.Kind == trace.KindTool {
			inBatch++
		}
	}
	if inBatch != 2 { // the skipped call never ran
		t.Fatalf("calls under batch = %d", inBatch)
	}
	var remote, server, onServer bool
	for _, s := range byName["crm.get_orders"] {
		remote = remote || s.Attrs["remote"] == true
	}
	for _, s := range spans {
		if s.Kind == trace.KindHTTP {
			server = true
			for _, c := range spans {
				onServer = onServer || (c.ParentID == s.SpanID && c.Name == "crm.get_orders")
			}
		}
	}
	if !remote || !server || !onServer {
		t.Fatalf("remote=%v server=%v nested=%v", remote, server, onServer)
	}
}

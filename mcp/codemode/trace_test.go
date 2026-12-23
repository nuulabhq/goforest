package codemode

import (
	"context"
	"testing"

	"github.com/nuulabhq/goforest/mcp/toolhub"
	"github.com/nuulabhq/goforest/trace"
)

func TestTrace_RunSpans(t *testing.T) {
	store := trace.NewMemoryStore(10)
	ctx, root := trace.Start(trace.WithRecorder(context.Background(), store), trace.KindAgent, "agent")
	r := New(hub(t), Options{})

	res, err := r.Run(ctx, `
		const cs = call("crm.customers", {});
		const rs = parallel(cs.map(c => ({tool: "crm.orders", args: {id: c.id}})));
		return rs.length;`, toolhub.RunOptions{})
	if err != nil || res.Error != "" {
		t.Fatalf("run: %v %+v", err, res)
	}
	bad, _ := r.Run(ctx, `tools.call("crm.fail", {})`, toolhub.RunOptions{})
	root.End(nil)

	spans, _ := store.Trace(root.TraceID)
	var runs []trace.SpanData
	for _, s := range spans {
		if s.Name == "codemode.run" {
			runs = append(runs, s)
		}
	}
	if len(runs) != 2 {
		t.Fatalf("runs = %d", len(runs))
	}
	ok, failed := runs[0], runs[1]
	if ok.ParentID != root.SpanID || ok.Attrs["calls"] != 4 || ok.Output != "3" || ok.Status != trace.StatusOK || ok.Attrs["code_bytes"] == 0 {
		t.Fatalf("run span = %+v", ok)
	}
	if failed.Status != trace.StatusError || bad.Error == "" {
		t.Fatalf("failed script span = %+v", failed)
	}
	children := map[string]int{}
	var batchID string
	for _, s := range spans {
		if s.ParentID == ok.SpanID {
			children[s.Name]++
			if s.Name == "toolhub.batch" {
				batchID = s.SpanID
			}
		}
	}
	if children["crm.customers"] != 1 || children["toolhub.batch"] != 1 {
		t.Fatalf("children = %v", children)
	}
	n := 0
	for _, s := range spans {
		if s.ParentID == batchID && s.Name == "crm.orders" {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("batched orders = %d", n)
	}
}

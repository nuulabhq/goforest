package trace

import (
	"testing"
	"time"
)

func TestGRPCMappingAndTail(t *testing.T) {
	d := SpanData{TraceID: "test", SpanID: "child", ParentID: "root", Start: time.Now(), End: time.Now()}
	req, err := grpcMessage([]SpanData{d}, OTLPConfig{ServiceName: "test"})
	if err != nil {
		t.Fatal(err)
	}
	span := req.ResourceSpans[0].ScopeSpans[0].Spans[0]
	if len(span.TraceId) != 16 || len(span.ParentSpanId) != 8 {
		t.Fatal(span)
	}
	store := NewMemoryStore(10)
	ch, cancel := store.Subscribe(2)
	defer cancel()
	s := &Sampled{Next: store, KeepErrors: true}
	s.OnEnd(d)
	if len(ch) != 0 {
		t.Fatal("early emission")
	}
	d.SpanID = "root"
	d.ParentID = ""
	d.Status = StatusError
	s.OnEnd(d)
	if len(ch) != 2 {
		t.Fatal("missing child or root")
	}
}

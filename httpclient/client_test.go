package httpclient_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/httpclient"
	"github.com/nuulabhq/goforest/trace"
)

func TestHTTPClientGenericRetriesInterceptorsAndTracing(t *testing.T) {
	var attempts atomic.Int32
	var receivedTraceParent string
	var receivedCustomHdr string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedTraceParent = r.Header.Get(trace.TraceParentKey)
		receivedCustomHdr = r.Header.Get("X-Intercepted")
		if r.URL.Path == "/flaky" && attempts.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"temporary"}`))
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/echo" {
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"echo": in["msg"]})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer srv.Close()

	store := trace.NewMemoryStore(50)
	trace.SetRecorder(store)
	defer trace.SetRecorder(nil)

	app := forest.New([]*forest.Module{
		httpclient.Module(httpclient.Config{
			BaseURL:   srv.URL,
			Timeout:   5 * time.Second,
			Retries:   3,
			RetryWait: 5 * time.Millisecond,
		}),
	})
	if err := app.Init(context.Background()); err != nil {
		t.Fatalf("app.Init: %v", err)
	}
	client := forest.MustResolve[*httpclient.Client](app.Container())
	client.UseRequest(func(req *http.Request) error {
		req.Header.Set("X-Intercepted", "yes")
		return nil
	})

	// 1. Retries automatically recover from 2 transient 503s on /flaky
	ctx, rootSpan := trace.Start(context.Background(), trace.KindHTTP, "GET /caller")
	res, err := httpclient.Get[map[string]string](ctx, client, "/flaky")
	rootSpan.End(nil)
	if err != nil || res.Data["status"] != "ok" || attempts.Load() != 3 {
		t.Fatalf("expected 3 attempts to succeed: attempts=%d res=%+v err=%v", attempts.Load(), res, err)
	}
	if receivedCustomHdr != "yes" {
		t.Fatalf("expected request interceptor header, got %q", receivedCustomHdr)
	}
	if receivedTraceParent == "" {
		t.Fatalf("expected W3C traceparent propagated on outbound HTTP call")
	}

	// 2. Typed generic Post[Req, Res]
	postRes, err := httpclient.Post[map[string]string, map[string]string](context.Background(), client, "/echo", map[string]string{"msg": "timber"})
	if err != nil || postRes.Data["echo"] != "timber" {
		t.Fatalf("Post echo: res=%+v err=%v", postRes, err)
	}
}

package trace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
)

// OTLPConfig configures an OTLPExporter (OTLP/HTTP with JSON encoding).
type OTLPConfig struct {
	GRPC bool
	// Endpoint is the collector base URL, e.g. "http://localhost:4318" (Jaeger,
	// Tempo, an OpenTelemetry Collector) or "https://api.honeycomb.io".
	// "/v1/traces" is appended unless the URL already ends with it.
	Endpoint string
	// Headers are sent with every request (e.g. "x-honeycomb-team": key).
	Headers map[string]string
	// ServiceName is the service.name resource attribute (default "forest").
	ServiceName string
	// ResourceAttrs are extra resource attributes (deployment.environment, ...).
	ResourceAttrs map[string]string
	// BatchSize is the max spans per request (default 512).
	BatchSize int
	// FlushInterval is the max time a span waits before being sent (default 2s).
	FlushInterval time.Duration
	// QueueSize bounds spans waiting to be sent; beyond it spans are dropped
	// (default 8192).
	QueueSize int
	// Timeout per request (default 10s).
	Timeout time.Duration
	// Client overrides the HTTP client.
	Client *http.Client
}

// OTLPConfigFromEnv reads the standard OpenTelemetry variables:
// OTEL_EXPORTER_OTLP_TRACES_ENDPOINT (used as is) or OTEL_EXPORTER_OTLP_ENDPOINT
// (base URL), OTEL_EXPORTER_OTLP_HEADERS / OTEL_EXPORTER_OTLP_TRACES_HEADERS
// ("k=v,k2=v2") and OTEL_SERVICE_NAME. ok is false when no endpoint is set.
func OTLPConfigFromEnv() (cfg OTLPConfig, ok bool) {
	if ep := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"); ep != "" {
		cfg.Endpoint = ep
	} else {
		cfg.Endpoint = os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	}
	if cfg.Endpoint == "" {
		return cfg, false
	}
	protocol := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL")
	if protocol == "" {
		protocol = os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
	}
	cfg.GRPC = protocol == "grpc"
	cfg.Headers = ParseOTLPHeaders(os.Getenv("OTEL_EXPORTER_OTLP_HEADERS"))
	for k, v := range ParseOTLPHeaders(os.Getenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS")) {
		cfg.Headers[k] = v
	}
	cfg.ServiceName = os.Getenv("OTEL_SERVICE_NAME")
	return cfg, true
}

// ParseOTLPHeaders parses "k=v,k2=v2" (values may be URL-escaped by convention;
// they are used verbatim).
func ParseOTLPHeaders(s string) map[string]string {
	out := map[string]string{}
	for _, pair := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(pair, "=")
		if k = strings.TrimSpace(k); ok && k != "" {
			out[k] = strings.TrimSpace(v)
		}
	}
	return out
}

// OTLPExporter is a Recorder that batches finished spans and posts them to an
// OTLP/HTTP collector as JSON. It uses only the standard library. Spans that
// do not fit in the queue, or whose batch fails to send, are counted in
// Dropped; Err reports the last export error.
type OTLPExporter struct {
	conn     *grpc.ClientConn
	cfg      OTLPConfig
	url      string
	ch       chan SpanData
	flushReq chan chan error
	stop     chan struct{}
	done     chan struct{}
	closed   atomic.Bool
	once     sync.Once

	dropped  atomic.Int64
	exported atomic.Int64
	errMu    sync.Mutex
	lastErr  error
}

// NewOTLPExporter starts an exporter. Call Shutdown to flush on exit.
func NewOTLPExporter(cfg OTLPConfig) (*OTLPExporter, error) {
	if cfg.Endpoint == "" {
		return nil, errors.New("trace: OTLP endpoint is required")
	}
	if cfg.ServiceName == "" {
		cfg.ServiceName = "forest"
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 512
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = 2 * time.Second
	}
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 8192
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: cfg.Timeout}
	}
	url := strings.TrimRight(cfg.Endpoint, "/")
	if !strings.HasSuffix(url, "/v1/traces") {
		url += "/v1/traces"
	}
	e := &OTLPExporter{
		cfg:      cfg,
		url:      url,
		ch:       make(chan SpanData, cfg.QueueSize),
		flushReq: make(chan chan error),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
	if cfg.GRPC {
		conn, err := dialCollector(cfg.Endpoint)
		if err != nil {
			return nil, err
		}
		e.conn = conn
	}
	go e.loop()
	return e, nil
}

// OnStart implements Recorder (OTLP only receives finished spans).
func (e *OTLPExporter) OnStart(SpanData) {}

// OnEnd implements Recorder. It never blocks.
func (e *OTLPExporter) OnEnd(s SpanData) {
	if e.closed.Load() {
		e.dropped.Add(1)
		return
	}
	select {
	case e.ch <- s:
	default:
		e.dropped.Add(1)
	}
}

// Dropped returns how many spans were not exported.
func (e *OTLPExporter) Dropped() int64 { return e.dropped.Load() }

// Exported returns how many spans the collector accepted.
func (e *OTLPExporter) Exported() int64 { return e.exported.Load() }

// Err returns the last export error (nil after a later success).
func (e *OTLPExporter) Err() error {
	e.errMu.Lock()
	defer e.errMu.Unlock()
	return e.lastErr
}

// Flush sends every queued span now.
func (e *OTLPExporter) Flush(ctx context.Context) error {
	reply := make(chan error, 1)
	select {
	case e.flushReq <- reply:
	case <-e.done:
		return e.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown flushes queued spans and stops the exporter.
func (e *OTLPExporter) Shutdown(ctx context.Context) error {
	e.once.Do(func() {
		e.closed.Store(true)
		close(e.stop)
	})
	select {
	case <-e.done:
		return e.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e *OTLPExporter) loop() {
	defer close(e.done)
	if e.conn != nil {
		defer e.conn.Close()
	}
	t := time.NewTicker(e.cfg.FlushInterval)
	defer t.Stop()
	var batch []SpanData
	send := func() error {
		var err error
		for len(batch) > 0 {
			n := min(len(batch), e.cfg.BatchSize)
			if xerr := e.export(batch[:n]); xerr != nil {
				err = xerr
			}
			batch = batch[n:]
		}
		batch = nil
		return err
	}
	drain := func() {
		for {
			select {
			case s := <-e.ch:
				batch = append(batch, s)
			default:
				return
			}
		}
	}
	for {
		select {
		case s := <-e.ch:
			batch = append(batch, s)
			if len(batch) >= e.cfg.BatchSize {
				_ = send()
			}
		case <-t.C:
			_ = send()
		case reply := <-e.flushReq:
			drain()
			reply <- send()
		case <-e.stop:
			drain()
			_ = send()
			return
		}
	}
}

func (e *OTLPExporter) export(spans []SpanData) error {
	err := e.sendBatch(spans)
	e.errMu.Lock()
	e.lastErr = err
	e.errMu.Unlock()
	if err != nil {
		e.dropped.Add(int64(len(spans)))
		return err
	}
	e.exported.Add(int64(len(spans)))
	return nil
}

func (e *OTLPExporter) post(body []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), e.cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range e.cfg.Headers {
		req.Header.Set(k, v)
	}
	resp, err := e.cfg.Client.Do(req)
	if err != nil {
		return fmt.Errorf("trace: OTLP export: %w", err)
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("trace: OTLP export: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

/* ───────────────────────── OTLP JSON encoding ───────────────────────── */

// OTLP span kinds.
const (
	otlpKindInternal = 1
	otlpKindServer   = 2
	otlpKindClient   = 3
	otlpKindConsumer = 5
)

// EncodeOTLP converts spans into an OTLP ExportTraceServiceRequest (JSON
// mapping, as accepted by POST /v1/traces). Trace and span ids that are not
// W3C-shaped hex are hashed into valid ids; the original is kept in the
// forest.trace_id / forest.span_id attributes.
func EncodeOTLP(spans []SpanData, serviceName string, resourceAttrs map[string]string) map[string]any {
	res := []map[string]any{kv("service.name", serviceName), kv("telemetry.sdk.name", "forest")}
	keys := make([]string, 0, len(resourceAttrs))
	for k := range resourceAttrs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		res = append(res, kv(k, resourceAttrs[k]))
	}
	out := make([]map[string]any, 0, len(spans))
	for _, s := range spans {
		out = append(out, encodeSpan(s))
	}
	return map[string]any{"resourceSpans": []any{map[string]any{
		"resource": map[string]any{"attributes": res},
		"scopeSpans": []any{map[string]any{
			"scope": map[string]any{"name": "github.com/nuulabhq/goforest/trace"},
			"spans": out,
		}},
	}}}
}

func encodeSpan(s SpanData) map[string]any {
	attrs := make([]map[string]any, 0, len(s.Attrs)+6)
	keys := make([]string, 0, len(s.Attrs))
	for k := range s.Attrs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		attrs = append(attrs, kv(k, s.Attrs[k]))
	}
	attrs = append(attrs, kv("forest.kind", string(s.Kind)))
	// OpenTelemetry semantic-convention aliases, so backends light up their
	// LLM / HTTP views.
	alias := func(from, to string) {
		if v, ok := s.Attrs[from]; ok {
			attrs = append(attrs, kv(to, v))
		}
	}
	switch s.Kind {
	case KindLLM:
		attrs = append(attrs, kv("gen_ai.operation.name", "chat"))
		alias(AttrProvider, "gen_ai.system")
		alias(AttrModel, "gen_ai.request.model")
		alias(AttrTokensIn, "gen_ai.usage.input_tokens")
		alias(AttrTokensOut, "gen_ai.usage.output_tokens")
		alias(AttrCacheReadTokens, "gen_ai.usage.cache_read_input_tokens")
		alias(AttrCacheWriteTokens, "gen_ai.usage.cache_creation_input_tokens")
		alias(AttrReasoningTokens, "gen_ai.usage.reasoning_tokens")
	case KindTool:
		attrs = append(attrs, kv("gen_ai.operation.name", "execute_tool"))
		alias(AttrTool, "gen_ai.tool.name")
	case KindAgent:
		attrs = append(attrs, kv("gen_ai.operation.name", "invoke_agent"))
		alias(AttrAgentID, "gen_ai.agent.name")
	case KindHTTP:
		alias(AttrHTTPMethod, "http.request.method")
		alias(AttrHTTPStatus, "http.response.status_code")
	}
	if s.Input != "" {
		attrs = append(attrs, kv("forest.input", s.Input))
	}
	if s.Output != "" {
		attrs = append(attrs, kv("forest.output", s.Output))
	}
	traceID := otlpID(s.TraceID, 32)
	if traceID != s.TraceID {
		attrs = append(attrs, kv("forest.trace_id", s.TraceID))
	}
	spanID := otlpID(s.SpanID, 16)
	if spanID != s.SpanID {
		attrs = append(attrs, kv("forest.span_id", s.SpanID))
	}

	kind := otlpKindInternal
	switch s.Kind {
	case KindHTTP:
		kind = otlpKindServer
	case KindLLM:
		kind = otlpKindClient
	case KindJob:
		kind = otlpKindConsumer
	}
	end := s.End
	if end.IsZero() {
		end = s.Start
	}
	status := map[string]any{"code": 0}
	switch s.Status {
	case StatusOK:
		status = map[string]any{"code": 1}
	case StatusError, StatusCancelled:
		status = map[string]any{"code": 2, "message": s.Error}
	}
	span := map[string]any{
		"traceId":           traceID,
		"spanId":            spanID,
		"name":              s.Name,
		"kind":              kind,
		"startTimeUnixNano": strconv.FormatInt(s.Start.UnixNano(), 10),
		"endTimeUnixNano":   strconv.FormatInt(end.UnixNano(), 10),
		"attributes":        attrs,
		"status":            status,
	}
	if s.ParentID != "" {
		span["parentSpanId"] = otlpID(s.ParentID, 16)
	}
	if len(s.Events) > 0 {
		evs := make([]map[string]any, 0, len(s.Events))
		for _, ev := range s.Events {
			ea := make([]map[string]any, 0, len(ev.Attrs))
			ekeys := make([]string, 0, len(ev.Attrs))
			for k := range ev.Attrs {
				ekeys = append(ekeys, k)
			}
			sort.Strings(ekeys)
			for _, k := range ekeys {
				ea = append(ea, kv(k, ev.Attrs[k]))
			}
			evs = append(evs, map[string]any{
				"timeUnixNano": strconv.FormatInt(ev.Time.UnixNano(), 10),
				"name":         ev.Name,
				"attributes":   ea,
			})
		}
		span["events"] = evs
	}
	return span
}

// otlpID returns id when it is valid lowercase hex of length n, otherwise a
// stable hash of it.
func otlpID(id string, n int) string {
	if isHexID(id, n) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:n/2])
}

func kv(key string, v any) map[string]any {
	return map[string]any{"key": key, "value": anyValue(v)}
}

func anyValue(v any) map[string]any {
	switch t := v.(type) {
	case nil:
		return map[string]any{"stringValue": ""}
	case string:
		return map[string]any{"stringValue": t}
	case bool:
		return map[string]any{"boolValue": t}
	case int:
		return intValue(int64(t))
	case int8:
		return intValue(int64(t))
	case int16:
		return intValue(int64(t))
	case int32:
		return intValue(int64(t))
	case int64:
		return intValue(t)
	case uint:
		return intValue(int64(t))
	case uint8:
		return intValue(int64(t))
	case uint16:
		return intValue(int64(t))
	case uint32:
		return intValue(int64(t))
	case uint64:
		return intValue(int64(t))
	case float32:
		return floatValue(float64(t))
	case float64:
		return floatValue(t)
	case []string:
		vals := make([]map[string]any, len(t))
		for i, x := range t {
			vals[i] = anyValue(x)
		}
		return map[string]any{"arrayValue": map[string]any{"values": vals}}
	case []any:
		vals := make([]map[string]any, len(t))
		for i, x := range t {
			vals[i] = anyValue(x)
		}
		return map[string]any{"arrayValue": map[string]any{"values": vals}}
	case time.Time:
		return map[string]any{"stringValue": t.Format(time.RFC3339Nano)}
	}
	return map[string]any{"stringValue": stringOf(v)}
}

func intValue(n int64) map[string]any {
	return map[string]any{"intValue": strconv.FormatInt(n, 10)}
}

func floatValue(f float64) map[string]any {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return map[string]any{"stringValue": strconv.FormatFloat(f, 'g', -1, 64)}
	}
	return map[string]any{"doubleValue": f}
}

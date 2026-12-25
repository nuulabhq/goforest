package trace

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func dialCollector(endpoint string) (*grpc.ClientConn, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || strings.Trim(u.Path, "/") != "" {
		return nil, errors.New("use an HTTP or HTTPS base URL for OTLP/gRPC")
	}
	var creds credentials.TransportCredentials = credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	if u.Scheme == "http" {
		creds = insecure.NewCredentials()
	}
	return grpc.NewClient(u.Host, grpc.WithTransportCredentials(creds))
}

// OTLP JSON uses hex identifiers while protobuf JSON encodes bytes as base64.
func grpcMessage(spans []SpanData, cfg OTLPConfig) (*collector.ExportTraceServiceRequest, error) {
	doc := EncodeOTLP(spans, cfg.ServiceName, cfg.ResourceAttrs)
	scope := doc["resourceSpans"].([]any)[0].(map[string]any)["scopeSpans"].([]any)[0].(map[string]any)
	for _, span := range scope["spans"].([]map[string]any) {
		for _, key := range []string{"traceId", "spanId", "parentSpanId"} {
			if v, ok := span[key].(string); ok {
				data, err := hex.DecodeString(v)
				if err != nil {
					return nil, err
				}
				span[key] = base64.StdEncoding.EncodeToString(data)
			}
		}
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	req := new(collector.ExportTraceServiceRequest)
	return req, protojson.Unmarshal(data, req)
}

// sendBatch returns the rejected span count on a successful RPC or HTTP
// response. Transport and encoding failures apply to the whole batch.
func (e *OTLPExporter) sendBatch(spans []SpanData) (int64, error) {
	if e.conn == nil && !e.cfg.HTTPProtobuf {
		body, err := json.Marshal(EncodeOTLP(spans, e.cfg.ServiceName, e.cfg.ResourceAttrs))
		if err != nil {
			return 0, errors.New("trace: OTLP JSON encoding failed")
		}
		return e.post(body)
	}
	req, err := grpcMessage(spans, e.cfg)
	if err != nil {
		return 0, errors.New("trace: OTLP request encoding failed")
	}
	if e.cfg.HTTPProtobuf {
		body, err := proto.Marshal(req)
		if err != nil {
			return 0, errors.New("trace: OTLP protobuf encoding failed")
		}
		return e.post(body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), e.cfg.Timeout)
	defer cancel()
	ctx = metadata.NewOutgoingContext(ctx, metadata.New(e.cfg.Headers))
	res, err := collector.NewTraceServiceClient(e.conn).Export(ctx, req)
	if err != nil {
		return 0, fmt.Errorf("trace: OTLP export: gRPC %s", status.Code(err))
	}
	return res.GetPartialSuccess().GetRejectedSpans(), nil
}

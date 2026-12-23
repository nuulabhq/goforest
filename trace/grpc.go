package trace

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protojson"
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
func (e *OTLPExporter) sendBatch(spans []SpanData) error {
	if e.conn == nil {
		body, err := json.Marshal(EncodeOTLP(spans, e.cfg.ServiceName, e.cfg.ResourceAttrs))
		if err != nil {
			return err
		}
		return e.post(body)
	}
	req, err := grpcMessage(spans, e.cfg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), e.cfg.Timeout)
	defer cancel()
	ctx = metadata.NewOutgoingContext(ctx, metadata.New(e.cfg.Headers))
	res, err := collector.NewTraceServiceClient(e.conn).Export(ctx, req)
	if err == nil && res.GetPartialSuccess().GetRejectedSpans() > 0 {
		return errors.New("trace collector rejected spans")
	}
	return err
}

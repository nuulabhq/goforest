// Package aitrace connects Forest to an explicitly selected telemetry backend.
// Its exporters retain execution metadata and omit prompts, tool arguments,
// outputs, events and error messages. Use non-sensitive service, project,
// agent, tool and model identifiers. Other recorders retain their own policy.
package aitrace

import (
	"errors"
	"os"
	"strings"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/internal/telemetryurl"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/trajectdb"
)

// FromEnv starts a metadata-only exporter for FOREST_AI_BACKEND. Supported
// choices are trajectdb, langfuse, phoenix and otlp. Nothing is sent until
// you attach the recorder. Call Shutdown once when your process exits.
func FromEnv() (*trace.OTLPExporter, error) {
	cfg := trace.OTLPConfig{AIMetadata: true, HTTPProtobuf: true, ServiceName: os.Getenv("OTEL_SERVICE_NAME")}
	switch os.Getenv("FOREST_AI_BACKEND") {
	case "trajectdb":
		client, err := trajectdb.FromEnv()
		if err != nil {
			return nil, err
		}
		return client.Exporter()
	case "langfuse":
		base, err := telemetryurl.Base(os.Getenv("LANGFUSE_BASE_URL"))
		if err != nil {
			return nil, errors.New("aitrace: set LANGFUSE_BASE_URL to the HTTPS or local Langfuse base URL")
		}
		secret, project := os.Getenv("LANGFUSE_SECRET_KEY"), os.Getenv("LANGFUSE_PROJECT_ID")
		if !telemetryurl.Token(secret) || !telemetryurl.Token(project) {
			return nil, errors.New("aitrace: set LANGFUSE_SECRET_KEY and LANGFUSE_PROJECT_ID")
		}
		cfg.Endpoint = strings.TrimSuffix(base, "/api/public/otel") + "/api/public/otel"
		cfg.Headers = map[string]string{
			"Authorization":                "Bearer " + secret,
			"langfuse-project-id":          project,
			"x-langfuse-ingestion-version": "4",
		}
	case "phoenix":
		cfg.Endpoint = os.Getenv("PHOENIX_COLLECTOR_ENDPOINT")
		if cfg.Endpoint == "" {
			cfg.Endpoint = "http://127.0.0.1:6006"
		}
		project := os.Getenv("PHOENIX_PROJECT_NAME")
		if project == "" {
			project = "forest"
		}
		cfg.ResourceAttrs = map[string]string{"openinference.project.name": project}
		if key := os.Getenv("PHOENIX_API_KEY"); key != "" {
			if !telemetryurl.Token(key) {
				return nil, errors.New("aitrace: invalid PHOENIX_API_KEY")
			}
			cfg.Headers = map[string]string{"Authorization": "Bearer " + key}
		}
	case "otlp":
		var ok bool
		cfg, ok = trace.OTLPConfigFromEnv()
		if !ok {
			return nil, errors.New("aitrace: set OTEL_EXPORTER_OTLP_ENDPOINT or OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")
		}
		cfg.AIMetadata = true
		protocol := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL")
		if protocol == "" {
			protocol = os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
		}
		switch protocol {
		case "", "http/json", "http/protobuf", "grpc":
		default:
			return nil, errors.New("aitrace: choose http/json, http/protobuf or grpc for OTLP")
		}
	default:
		return nil, errors.New("aitrace: set FOREST_AI_BACKEND to trajectdb, langfuse, phoenix or otlp")
	}
	base, err := telemetryurl.Base(cfg.Endpoint)
	if err != nil {
		return nil, err
	}
	cfg.Endpoint = base
	return trace.NewOTLPExporter(cfg)
}

// Interceptor adds out to each request's existing recorders, then starts
// the HTTP span with trace.Interceptor. Install once and pass c.Context()
// to model, agent and tool calls. There is no process-wide recorder change.
func Interceptor(out *trace.OTLPExporter) forest.Interceptor {
	httpTrace := trace.Interceptor()
	return forest.InterceptorFunc(func(c *forest.Ctx, next forest.HandlerFunc) error {
		if out != nil {
			c.WithContext(trace.WithAdditionalRecorder(c.Context(), out))
		}
		return httpTrace.Intercept(c, next)
	})
}

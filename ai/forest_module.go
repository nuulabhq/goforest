package ai

import (
	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/core"
)

// Module creates a global Forest AIModule providing *ai.Service (and core.LLM if supplied).
func Module(model core.LLM, guardrails ...*Guardrails) *forest.Module {
	svc := NewService(model, guardrails...)
	defs := []forest.ProviderDef{
		forest.Value(svc),
	}
	if model != nil {
		defs = append(defs, forest.Value[core.LLM](model))
	}
	return forest.NewModule("ai").
		Global().
		Providers(defs...)
}

// ModuleWithConfig creates a global Forest AIModule with named chat models,
// named embedding models, pricing, budgets, defaults, retries, timeouts, and
// fallback chains. It provides *ai.Service, the default core.LLM, and the
// default core.Embedder in the DI container.
func ModuleWithConfig(cfg ModuleConfig) *forest.Module {
	svc := NewServiceWithConfig(cfg)
	defs := []forest.ProviderDef{
		forest.Value(svc),
	}
	if svc.Model != nil {
		defs = append(defs, forest.Value[core.LLM](svc.Model))
	}
	if emb, err := svc.EmbedderByName(""); err == nil && emb != nil {
		defs = append(defs, forest.Value[core.Embedder](emb))
	}
	return forest.NewModule("ai").
		Global().
		Providers(defs...)
}

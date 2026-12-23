package ai

import (
	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/core"
)

// Service exposes Forest's AI SDK capabilities as an injectable NestJS-style provider.
type Service struct {
	Model      core.LLM
	Guardrails *Guardrails
}

// NewService constructs an injectable *ai.Service.
func NewService(model core.LLM, guardrails ...*Guardrails) *Service {
	var g *Guardrails
	if len(guardrails) > 0 {
		g = guardrails[0]
	}
	return &Service{Model: model, Guardrails: g}
}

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

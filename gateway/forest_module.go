package gateway

import (
	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/core"
)

// Module creates a global Forest GatewayModule providing *gateway.Gateway
// (and binding core.LLM to a routed model if defaultModel is non-empty).
func Module(gw *Gateway, defaultModel ...string) *forest.Module {
	if gw == nil {
		gw = New(Config{})
	}
	providers := []forest.ProviderDef{
		forest.Value(gw),
	}
	if len(defaultModel) > 0 && defaultModel[0] != "" {
		modelName := defaultModel[0]
		providers = append(providers, forest.Factory(func(_ *forest.Container) (core.LLM, error) {
			return gw.Model(modelName), nil
		}))
	}
	return forest.NewModule("gateway").
		Global().
		Providers(providers...)
}

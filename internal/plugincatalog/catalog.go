// Package plugincatalog supplies the same first-party releases to the CLI and docs.
package plugincatalog

import (
	"github.com/nuulabhq/goforest/plugin/registry"
	"github.com/nuulabhq/goforest/plugin/scaffold"
)

// These examples are rendered by the same authoring path as community releases.
// Only bundles built into this binary can claim the official tier.
var pluginExamples = []scaffold.Options{
	{ID: "forest/collections", Description: "Collection and item tables with reviewed migrations, REST, GraphQL and a typed client.", Features: []string{"graphql", "sdk"}},
	{ID: "forest/dispatch", Description: "Signed webhook, application command, worker and workflow examples.", Features: []string{"webhook", "command", "job", "workflow"}},
	{ID: "forest/greeting", Description: "A visitor greeting shared by REST, TypeScript, AI and MCP."},
}

// Bundles returns the source distributed with this checkout.
func Bundles() ([]registry.Bundle, error) {
	var out []registry.Bundle
	for _, o := range pluginExamples {
		files, err := scaffold.Files(o)
		if err != nil {
			return nil, err
		}
		b, err := registry.Pack(files)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// Package manifest defines the portable, data-only contract for a Forest plugin.
package manifest

const Filename = "forest.plugin.json"

type Manifest struct {
	SchemaVersion int      `json:"schema_version"`
	ID            string   `json:"id"`
	Version       string   `json:"version"`
	Forest        string   `json:"forest"` // minimum supported Forest version
	Description   string   `json:"description"`
	Features      []string `json:"features"`
	Config        []string `json:"config,omitempty"` // required environment variable names, never values
	Actions       []Action `json:"actions"`
}

type Action struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Input       map[string]Field `json:"input"`
	Output      map[string]Field `json:"output"`
	REST        string           `json:"rest,omitempty"` // POST /plugins/owner/name/action (no method prefix)
	SDK         bool             `json:"sdk,omitempty"`
	AI          bool             `json:"ai,omitempty"`
	MCP         bool             `json:"mcp,omitempty"`
	ReadOnly    bool             `json:"read_only,omitempty"`
	Permission  string           `json:"permission,omitempty"`
	Approval    bool             `json:"approval,omitempty"`
}

type Field struct {
	Type        string `json:"type"` // string, integer, number, boolean
	Optional    bool   `json:"optional,omitempty"`
	Description string `json:"description,omitempty"`
}

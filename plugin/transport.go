package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/plugin/manifest"
	"github.com/nuulabhq/goforest/tools"
)

func (p *Plugin) ready() error {
	for _, a := range p.actions {
		if a.prepare == nil {
			return fmt.Errorf("plugin %s: missing binding for %s", p.id, a.Name)
		}
	}
	return nil
}

// Module returns an ordinary Forest module. Only declared REST actions are
// mounted. Each accepts POST application/json with a body of at most 1 MiB.
func (p *Plugin) Module() (*forest.Module, error) {
	if err := p.ready(); err != nil {
		return nil, err
	}
	return forest.NewModule(p.id).Controllers(forest.ControllerFunc(func(r *forest.Router) {
		for i := range p.actions {
			a := &p.actions[i]
			if a.REST != "" {
				r.POST(a.REST, p.rest(a)).Summary(a.Description).Tags(p.id)
			}
		}
	})), nil
}

func (p *Plugin) rest(a *action) forest.HandlerFunc {
	return func(c *forest.Ctx) error {
		media, _, err := mime.ParseMediaType(c.Header("Content-Type"))
		if err != nil || media != "application/json" {
			return forest.NewHTTPError(http.StatusUnsupportedMediaType, "unsupported_media_type", "expected application/json")
		}
		if c.Request().Body == nil {
			return forest.BadRequest("expected a JSON object")
		}
		body, err := io.ReadAll(io.LimitReader(c.Request().Body, maxBytes+1))
		var limit *http.MaxBytesError
		if len(body) > maxBytes || errors.As(err, &limit) {
			return forest.NewHTTPError(http.StatusRequestEntityTooLarge, "body_too_large", "request body too large")
		}
		if err != nil {
			return forest.BadRequest("could not read request body")
		}
		out, err := p.call(c.Context(), a, "rest", c, body)
		switch {
		case err == nil:
			return c.Bytes(http.StatusOK, "application/json; charset=utf-8", out)
		case errors.Is(err, ErrInvalidInput):
			return forest.BadRequest("%s", ErrInvalidInput)
		case errors.Is(err, ErrForbidden):
			return forest.Forbidden("%s", ErrForbidden)
		case errors.Is(err, ErrApprovalRequired):
			return forest.Forbidden("%s", ErrApprovalRequired)
		default:
			return err
		}
	}
}

func schema(fields map[string]manifest.Field) tools.Schema {
	s := tools.Schema{Type: "object", Properties: make(map[string]tools.Property, len(fields))}
	for name, field := range fields {
		prop := tools.Property{Type: field.Type, Description: field.Description}
		if field.Type == "integer" {
			minimum, maximum := -9007199254740991.0, 9007199254740991.0
			prop.Minimum, prop.Maximum = &minimum, &maximum
		}
		s.Properties[name] = prop
		if !field.Optional {
			s.Required = append(s.Required, name)
		}
	}
	slices.Sort(s.Required)
	return s
}

// Avoid leaking raw application, credentials or upstream errors to a model.
func toolError(err error) error {
	for _, safe := range []error{ErrInvalidInput, ErrForbidden, ErrApprovalRequired, ErrInvalidOutput, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, safe) {
			return safe
		}
	}
	return errors.New("plugin: action failed")
}

// RegisterAI exports only actions marked ai. Configure a fresh registry at
// startup. Existing tools with the same qualified name are rejected.
func (p *Plugin) RegisterAI(reg *tools.Registry) error {
	if reg == nil {
		return errors.New("plugin: AI registry required")
	}
	if err := p.ready(); err != nil {
		return err
	}
	for _, a := range p.actions {
		if a.AI {
			name := manifest.ToolName(p.id, a.Name)
			if _, exists := reg.Get(name); exists {
				return fmt.Errorf("plugin: AI tool %s already registered", name)
			}
		}
	}
	for i := range p.actions {
		a := &p.actions[i]
		if !a.AI {
			continue
		}
		t := &tools.Tool{
			Name: manifest.ToolName(p.id, a.Name), Category: p.id,
			Description: a.Description, Parameters: schema(a.Input),
			Execute: func(ctx context.Context, input string) (string, error) {
				out, err := p.call(ctx, a, "ai", nil, json.RawMessage(input))
				if err != nil {
					return "", toolError(err)
				}
				return string(out), nil
			},
		}
		if err := reg.Register(t); err != nil {
			return err
		}
	}
	return nil
}

type closedSchema struct {
	tools.Schema
	AdditionalProperties bool `json:"additionalProperties"`
}

// RegisterMCP exports only actions marked mcp, with both input and output
// schemas. Register each plugin once per server. MCP annotations are hints,
// while host authorization and approvals are enforced by the shared call path.
func (p *Plugin) RegisterMCP(s *mcp.Server) error {
	if s == nil || s.Server == nil {
		return errors.New("plugin: MCP server required")
	}
	if err := p.ready(); err != nil {
		return err
	}
	for i := range p.actions {
		a := &p.actions[i]
		if !a.MCP {
			continue
		}
		mutating := !a.ReadOnly
		t := &sdk.Tool{
			Name: manifest.ToolName(p.id, a.Name), Description: a.Description,
			InputSchema: closedSchema{Schema: schema(a.Input)}, OutputSchema: closedSchema{Schema: schema(a.Output)},
			Annotations: &sdk.ToolAnnotations{ReadOnlyHint: a.ReadOnly, DestructiveHint: &mutating},
			Meta:        sdk.Meta{"forest/permission": a.Permission, "forest/approval": a.Approval},
		}
		s.AddTool(t, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			args := req.Params.Arguments
			if len(args) == 0 {
				args = json.RawMessage("{}")
			}
			out, err := p.call(ctx, a, "mcp", nil, args)
			if err != nil {
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: toolError(err).Error()}}}, nil
			}
			return &sdk.CallToolResult{
				StructuredContent: out,
				Content:           []sdk.Content{&sdk.TextContent{Text: string(out)}},
			}, nil
		})
	}
	return nil
}

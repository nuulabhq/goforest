package customtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nuulabhq/goforest/mcp"
)

/* ───────────────────────── HTTP management API ───────────────────────── */

// checkKind refuses script tools when this server cannot run them (code mode
// is off), so a definition is never saved that would fail on every call.
func (p *Provider) checkKind(d Definition) error {
	if d.Kind == KindScript && p.scripts == nil {
		return errors.New("customtools: script tools are disabled on this server (code mode is off); use kind \"http\"")
	}
	return nil
}

// Handler serves CRUD for definitions plus a test endpoint:
//
//	GET    /definitions              list
//	POST   /definitions              create
//	GET    /definitions/{name}       get
//	PUT    /definitions/{name}       replace
//	DELETE /definitions/{name}       delete
//	POST   /definitions/{name}/test  call the tool with a JSON body of arguments
//
// Mount it with http.StripPrefix. Protect it with your API's authentication:
// these endpoints create code and outbound HTTP calls that run on your server.
func Handler(p *Provider) http.Handler {
	store := p.store
	mux := http.NewServeMux()
	mux.HandleFunc("GET /definitions", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"tools": store.List()})
	})
	mux.HandleFunc("POST /definitions", func(w http.ResponseWriter, r *http.Request) {
		var d Definition
		if err := decode(r, &d); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if err := p.checkKind(d); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		created, err := store.Create(d)
		if err != nil {
			writeError(w, statusFor(err), err)
			return
		}
		writeJSON(w, http.StatusCreated, created)
	})
	mux.HandleFunc("GET /definitions/{name}", func(w http.ResponseWriter, r *http.Request) {
		d, err := store.Get(r.PathValue("name"))
		if err != nil {
			writeError(w, statusFor(err), err)
			return
		}
		writeJSON(w, http.StatusOK, d)
	})
	mux.HandleFunc("PUT /definitions/{name}", func(w http.ResponseWriter, r *http.Request) {
		var d Definition
		if err := decode(r, &d); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if err := p.checkKind(d); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		updated, err := store.Update(r.PathValue("name"), d)
		if err != nil {
			writeError(w, statusFor(err), err)
			return
		}
		writeJSON(w, http.StatusOK, updated)
	})
	mux.HandleFunc("DELETE /definitions/{name}", func(w http.ResponseWriter, r *http.Request) {
		if err := store.Delete(r.PathValue("name")); err != nil {
			writeError(w, statusFor(err), err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	})
	mux.HandleFunc("POST /definitions/{name}/test", func(w http.ResponseWriter, r *http.Request) {
		args, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil || (len(args) > 0 && !json.Valid(args)) {
			writeError(w, http.StatusBadRequest, errors.New("body must be a JSON object of arguments"))
			return
		}
		out, err := p.Call(r.Context(), r.PathValue("name"), args)
		if err != nil {
			writeError(w, http.StatusBadGateway, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]json.RawMessage{"output": out})
	})
	return mux
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 256<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid tool definition: %w", err)
	}
	return nil
}

func statusFor(err error) int {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrExists):
		return http.StatusConflict
	default:
		return http.StatusBadRequest
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

/* ───────────────────────── MCP management tools ───────────────────────── */

// ManagementOptions configure AddManagementTools.
type ManagementOptions struct {
	// AllowScripts lets models create script tools. HTTP tools are always allowed.
	AllowScripts bool
	// ReadOnly exposes only list/get (no create, update or delete).
	ReadOnly bool
}

type defIn struct {
	Name        string         `json:"name" jsonschema:"lowercase snake_case tool name"`
	Description string         `json:"description" jsonschema:"what the tool does and when to use it"`
	Kind        string         `json:"kind" jsonschema:"http or script"`
	InputSchema map[string]any `json:"input_schema,omitempty" jsonschema:"JSON Schema object for the arguments; inferred from {{placeholders}} when omitted"`
	ReadOnly    bool           `json:"read_only,omitempty"`
	Destructive bool           `json:"destructive,omitempty"`
	HTTP        *httpIn        `json:"http,omitempty" jsonschema:"for kind=http"`
	Script      *ScriptSpec    `json:"script,omitempty" jsonschema:"for kind=script: {code, timeout_ms}"`
}

type httpIn struct {
	Method    string            `json:"method,omitempty" jsonschema:"GET, POST, PUT, PATCH or DELETE (default GET)"`
	URL       string            `json:"url" jsonschema:"URL template, e.g. https://api.example.com/items/{{id}}"`
	Query     map[string]string `json:"query,omitempty"`
	Headers   map[string]string `json:"headers,omitempty" jsonschema:"header templates; {{env.NAME}} reads allow-listed env vars"`
	Body      map[string]any    `json:"body,omitempty" jsonschema:"JSON body template; a string exactly {{field}} keeps the argument's type"`
	Select    []string          `json:"select,omitempty" jsonschema:"paths to keep from the JSON response"`
	TimeoutMs int               `json:"timeout_ms,omitempty"`
}

func (in defIn) toDefinition() (Definition, error) {
	d := Definition{
		Name: in.Name, Description: in.Description, Kind: Kind(in.Kind),
		ReadOnly: in.ReadOnly, Destructive: in.Destructive, Script: in.Script,
	}
	if in.InputSchema != nil {
		b, err := json.Marshal(in.InputSchema)
		if err != nil {
			return d, err
		}
		d.InputSchema = b
	}
	if in.HTTP != nil {
		d.HTTP = &HTTPSpec{Method: in.HTTP.Method, URL: in.HTTP.URL, Query: in.HTTP.Query,
			Headers: in.HTTP.Headers, Select: in.HTTP.Select, TimeoutMs: in.HTTP.TimeoutMs}
		if in.HTTP.Body != nil {
			b, err := json.Marshal(in.HTTP.Body)
			if err != nil {
				return d, err
			}
			d.HTTP.Body = b
		}
	}
	return d, nil
}

type nameIn struct {
	Name string `json:"name"`
}

// AddManagementTools lets MCP clients manage custom tools:
// list_custom_tools, get_custom_tool and, unless ReadOnly, create_custom_tool,
// update_custom_tool and delete_custom_tool. New tools become callable
// immediately through the hub (e.g. via call_tools as "custom.<name>").
func AddManagementTools(s *mcp.Server, p *Provider, opts ManagementOptions) {
	store := p.store
	prefix := p.Name() + "."

	sdk.AddTool(s.Server, &sdk.Tool{
		Name:        "list_custom_tools",
		Description: "List user-defined tools (name, kind, description).",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, any, error) {
		type row struct {
			Name        string `json:"name"`
			Call        string `json:"call_as"`
			Kind        Kind   `json:"kind"`
			Description string `json:"description"`
		}
		rows := []row{}
		for _, d := range store.List() {
			rows = append(rows, row{d.Name, prefix + d.Name, d.Kind, d.Description})
		}
		return nil, map[string]any{"tools": rows}, nil
	})

	sdk.AddTool(s.Server, &sdk.Tool{
		Name:        "get_custom_tool",
		Description: "Get the full definition of a user-defined tool.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in nameIn) (*sdk.CallToolResult, any, error) {
		d, err := store.Get(in.Name)
		if err != nil {
			return nil, nil, err
		}
		return nil, d, nil
	})

	if opts.ReadOnly {
		return
	}
	check := func(d Definition) error {
		if d.Kind == KindScript && !opts.AllowScripts {
			return errors.New("creating script tools is disabled on this server; use kind=http")
		}
		return nil
	}

	sdk.AddTool(s.Server, &sdk.Tool{
		Name: "create_custom_tool",
		Description: `Create a reusable tool. kind=http calls an API from templates ({{arg}} placeholders);
kind=script runs JavaScript with "args" and the tool API (await tools.<source>.<tool>(...), parallel([...])).
The new tool is callable right away as custom.<name>.`,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in defIn) (*sdk.CallToolResult, any, error) {
		d, err := in.toDefinition()
		if err == nil {
			err = check(d)
		}
		if err != nil {
			return nil, nil, err
		}
		created, err := store.Create(d)
		if err != nil {
			return nil, nil, err
		}
		return nil, map[string]any{"created": created.Name, "call_as": prefix + created.Name, "input_schema": json.RawMessage(created.InputSchema)}, nil
	})

	sdk.AddTool(s.Server, &sdk.Tool{
		Name:        "update_custom_tool",
		Description: "Replace the definition of an existing user-defined tool (same fields as create_custom_tool).",
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in defIn) (*sdk.CallToolResult, any, error) {
		d, err := in.toDefinition()
		if err == nil {
			err = check(d)
		}
		if err != nil {
			return nil, nil, err
		}
		updated, err := store.Update(in.Name, d)
		if err != nil {
			return nil, nil, err
		}
		return nil, map[string]any{"updated": updated.Name}, nil
	})

	yes := true
	sdk.AddTool(s.Server, &sdk.Tool{
		Name:        "delete_custom_tool",
		Description: "Delete a user-defined tool.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: &yes},
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in nameIn) (*sdk.CallToolResult, any, error) {
		if err := store.Delete(in.Name); err != nil {
			return nil, nil, err
		}
		return nil, map[string]any{"deleted": in.Name}, nil
	})
}

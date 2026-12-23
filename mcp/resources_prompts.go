package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

/* ───────────────────────── Tool Context & Options ───────────────────────── */

type toolConfig struct {
	tool         *sdk.Tool
	scopes       []string
	guards       []Guard
	interceptors []Interceptor
}

// ToolOption customizes a tool definition, annotations, scopes, guards, or interceptors.
type ToolOption func(*toolConfig)

// ReadOnly marks a tool as not modifying its environment.
func ReadOnly() ToolOption {
	return func(c *toolConfig) {
		if c.tool.Annotations == nil {
			c.tool.Annotations = &sdk.ToolAnnotations{}
		}
		c.tool.Annotations.ReadOnlyHint = true
	}
}

// Destructive marks a tool as potentially destructive.
func Destructive() ToolOption {
	return func(c *toolConfig) {
		if c.tool.Annotations == nil {
			c.tool.Annotations = &sdk.ToolAnnotations{}
		}
		yes := true
		c.tool.Annotations.DestructiveHint = &yes
	}
}

// Idempotent marks a tool as safe to retry with the same arguments.
func Idempotent() ToolOption {
	return func(c *toolConfig) {
		if c.tool.Annotations == nil {
			c.tool.Annotations = &sdk.ToolAnnotations{}
		}
		c.tool.Annotations.IdempotentHint = true
	}
}

// OpenWorld sets the OpenWorldHint annotation on a tool.
func OpenWorld(v bool) ToolOption {
	return func(c *toolConfig) {
		if c.tool.Annotations == nil {
			c.tool.Annotations = &sdk.ToolAnnotations{}
		}
		c.tool.Annotations.OpenWorldHint = &v
	}
}

// Title sets a human-readable display title.
func Title(title string) ToolOption {
	return func(c *toolConfig) { c.tool.Title = title }
}

// Scopes requires the authenticated OAuth token to possess all given scopes
// before this tool may execute.
func Scopes(scopes ...string) ToolOption {
	return func(c *toolConfig) { c.scopes = append(c.scopes, scopes...) }
}

// WithGuards attaches per-tool guards that execute before the tool handler.
func WithGuards(guards ...Guard) ToolOption {
	return func(c *toolConfig) { c.guards = append(c.guards, guards...) }
}

// WithInterceptors attaches per-tool interceptors wrapping the tool handler.
func WithInterceptors(interceptors ...Interceptor) ToolOption {
	return func(c *toolConfig) { c.interceptors = append(c.interceptors, interceptors...) }
}

// AddToolWithContext registers a typed MCP tool that receives both the typed input
// and the active *ExecutionContext (for progress reporting, token claims, and headers).
func AddToolWithContext[In, Out any](
	s *Server,
	name, description string,
	fn func(ctx context.Context, ec *ExecutionContext, in In) (Out, error),
	opts ...ToolOption,
) {
	cfg := &toolConfig{tool: &sdk.Tool{Name: name, Description: description}}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	var perToolGuards []Guard
	if len(cfg.scopes) > 0 {
		perToolGuards = append(perToolGuards, RequireScopes(cfg.scopes...))
	}
	perToolGuards = append(perToolGuards, cfg.guards...)

	sdk.AddTool(s.Server, cfg.tool, func(ctx context.Context, req *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
		var zero Out
		ec := FromContext(ctx)
		if ec == nil {
			ec = extractExecutionContext(ctx, "tools/call", req)
			ctx = WithExecutionContext(ctx, ec)
		}
		if ec.Session == nil && req != nil {
			ec.Session = req.Session
		}
		if ec.ProgressToken == nil && req != nil && req.Params != nil {
			ec.ProgressToken = req.Params.GetProgressToken()
		}

		exec := func(c context.Context) (any, error) {
			if err := runGuardChain(c, ec, perToolGuards...); err != nil {
				return nil, err
			}
			return fn(c, ec, in)
		}
		out, err := runInterceptorChain(ctx, ec, cfg.interceptors, exec)
		if err != nil {
			return nil, zero, err
		}
		if out == nil {
			return nil, zero, nil
		}
		typed, ok := out.(Out)
		if !ok {
			return nil, zero, fmt.Errorf("mcp: tool %q interceptor returned %T, expected %T", name, out, zero)
		}
		return nil, typed, nil
	})
}

/* ───────────────────────── Resources & Templates ───────────────────────── */

// ResourceOption configures an MCP static resource or resource template.
type ResourceOption func(*resourceConfig)

type resourceConfig struct {
	description  string
	title        string
	mimeType     string
	scopes       []string
	guards       []Guard
	interceptors []Interceptor
}

// ResourceDescription sets a description hint for the model.
func ResourceDescription(desc string) ResourceOption {
	return func(c *resourceConfig) { c.description = desc }
}

// ResourceTitle sets a human-readable display title.
func ResourceTitle(title string) ResourceOption {
	return func(c *resourceConfig) { c.title = title }
}

// ResourceMIMEType sets the MIME type (e.g., "application/json", "text/plain").
func ResourceMIMEType(mime string) ResourceOption {
	return func(c *resourceConfig) { c.mimeType = mime }
}

// ResourceScopes requires OAuth scopes to read this resource.
func ResourceScopes(scopes ...string) ResourceOption {
	return func(c *resourceConfig) { c.scopes = append(c.scopes, scopes...) }
}

// ResourceGuards attaches guards to a resource or template.
func ResourceGuards(guards ...Guard) ResourceOption {
	return func(c *resourceConfig) { c.guards = append(c.guards, guards...) }
}

// ResourceInterceptors attaches interceptors to a resource or template.
func ResourceInterceptors(interceptors ...Interceptor) ResourceOption {
	return func(c *resourceConfig) { c.interceptors = append(c.interceptors, interceptors...) }
}

// ResourceContent is a convenient return value for AddResource / AddResourceTemplate.
type ResourceContent struct {
	URI      string
	MIMEType string
	Text     string
	Blob     []byte
}

// ResourceText returns a text ResourceContent.
func ResourceText(uri, mimeType, text string) ResourceContent {
	if mimeType == "" {
		mimeType = "text/plain"
	}
	return ResourceContent{URI: uri, MIMEType: mimeType, Text: text}
}

// ResourceJSON marshals v as JSON ResourceContent.
func ResourceJSON(uri string, v any) (ResourceContent, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return ResourceContent{}, err
	}
	return ResourceContent{URI: uri, MIMEType: "application/json", Text: string(b)}, nil
}

// ResourceHandlerFunc handles reading a static resource or template match.
type ResourceHandlerFunc func(ctx context.Context, ec *ExecutionContext) (ResourceContent, error)

// AddResource registers a static MCP resource with Forest guards, scopes, and interceptors.
func (s *Server) AddResource(uri, name string, fn ResourceHandlerFunc, opts ...ResourceOption) {
	cfg := &resourceConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	var guards []Guard
	if len(cfg.scopes) > 0 {
		guards = append(guards, RequireScopes(cfg.scopes...))
	}
	guards = append(guards, cfg.guards...)

	s.Server.AddResource(&sdk.Resource{
		URI:         uri,
		Name:        name,
		Title:       cfg.title,
		Description: cfg.description,
		MIMEType:    cfg.mimeType,
	}, func(ctx context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
		ec := FromContext(ctx)
		if ec == nil {
			ec = extractExecutionContext(ctx, "resources/read", req)
			ctx = WithExecutionContext(ctx, ec)
		}
		exec := func(c context.Context) (any, error) {
			if err := runGuardChain(c, ec, guards...); err != nil {
				return nil, err
			}
			return fn(c, ec)
		}
		out, err := runInterceptorChain(ctx, ec, cfg.interceptors, exec)
		if err != nil {
			return nil, err
		}
		content := out.(ResourceContent)
		if content.URI == "" {
			content.URI = req.Params.URI
		}
		if content.MIMEType == "" {
			content.MIMEType = cfg.mimeType
		}
		return &sdk.ReadResourceResult{
			Contents: []*sdk.ResourceContents{{
				URI:      content.URI,
				MIMEType: content.MIMEType,
				Text:     content.Text,
				Blob:     content.Blob,
			}},
		}, nil
	})
}

// AddResourceTemplate registers a dynamic RFC 6570-style URI template resource
// (for example, "tickets://{id}" or "users://{org}/{id}"). Matched path variables
// are automatically extracted into ec.Params and passed to fn.
func (s *Server) AddResourceTemplate(
	uriTemplate, name string,
	fn func(ctx context.Context, ec *ExecutionContext, params map[string]string) (ResourceContent, error),
	opts ...ResourceOption,
) {
	cfg := &resourceConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	var guards []Guard
	if len(cfg.scopes) > 0 {
		guards = append(guards, RequireScopes(cfg.scopes...))
	}
	guards = append(guards, cfg.guards...)

	matcher := compileURITemplate(uriTemplate)

	s.Server.AddResourceTemplate(&sdk.ResourceTemplate{
		URITemplate: uriTemplate,
		Name:        name,
		Title:       cfg.title,
		Description: cfg.description,
		MIMEType:    cfg.mimeType,
	}, func(ctx context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
		ec := FromContext(ctx)
		if ec == nil {
			ec = extractExecutionContext(ctx, "resources/read", req)
			ctx = WithExecutionContext(ctx, ec)
		}
		params := matcher.match(req.Params.URI)
		ec.Params = params

		exec := func(c context.Context) (any, error) {
			if err := runGuardChain(c, ec, guards...); err != nil {
				return nil, err
			}
			return fn(c, ec, params)
		}
		out, err := runInterceptorChain(ctx, ec, cfg.interceptors, exec)
		if err != nil {
			return nil, err
		}
		content := out.(ResourceContent)
		if content.URI == "" {
			content.URI = req.Params.URI
		}
		if content.MIMEType == "" {
			content.MIMEType = cfg.mimeType
		}
		return &sdk.ReadResourceResult{
			Contents: []*sdk.ResourceContents{{
				URI:      content.URI,
				MIMEType: content.MIMEType,
				Text:     content.Text,
				Blob:     content.Blob,
			}},
		}, nil
	})
}

type uriTemplateMatcher struct {
	re    *regexp.Regexp
	names []string
}

var templateVarRe = regexp.MustCompile(`\{([a-zA-Z0-9_]+)\}`)

func compileURITemplate(tpl string) uriTemplateMatcher {
	var names []string
	var b strings.Builder
	b.WriteString("^")
	last := 0
	for _, loc := range templateVarRe.FindAllStringSubmatchIndex(tpl, -1) {
		b.WriteString(regexp.QuoteMeta(tpl[last:loc[0]]))
		names = append(names, tpl[loc[2]:loc[3]])
		b.WriteString(`([^/]+)`)
		last = loc[1]
	}
	b.WriteString(regexp.QuoteMeta(tpl[last:]))
	b.WriteString("$")
	re, _ := regexp.Compile(b.String())
	return uriTemplateMatcher{re: re, names: names}
}

func (m uriTemplateMatcher) match(uri string) map[string]string {
	out := make(map[string]string, len(m.names))
	if m.re == nil {
		return out
	}
	sub := m.re.FindStringSubmatch(uri)
	if len(sub) != len(m.names)+1 {
		return out
	}
	for i, name := range m.names {
		out[name] = sub[i+1]
	}
	return out
}

/* ───────────────────────── Prompts ───────────────────────── */

// PromptOption configures a registered MCP prompt.
type PromptOption func(*promptConfig)

type promptConfig struct {
	title        string
	args         []*sdk.PromptArgument
	scopes       []string
	guards       []Guard
	interceptors []Interceptor
}

// PromptTitle sets a display title for the prompt.
func PromptTitle(title string) PromptOption {
	return func(c *promptConfig) { c.title = title }
}

// PromptArg declares a template argument accepted by the prompt.
func PromptArg(name, description string, required bool) PromptOption {
	return func(c *promptConfig) {
		c.args = append(c.args, &sdk.PromptArgument{
			Name:        name,
			Description: description,
			Required:    required,
		})
	}
}

// PromptScopes requires OAuth scopes to retrieve this prompt.
func PromptScopes(scopes ...string) PromptOption {
	return func(c *promptConfig) { c.scopes = append(c.scopes, scopes...) }
}

// PromptGuards attaches guards to a prompt.
func PromptGuards(guards ...Guard) PromptOption {
	return func(c *promptConfig) { c.guards = append(c.guards, guards...) }
}

// PromptInterceptors attaches interceptors to a prompt.
func PromptInterceptors(interceptors ...Interceptor) PromptOption {
	return func(c *promptConfig) { c.interceptors = append(c.interceptors, interceptors...) }
}

// PromptMessageSpec is a simple role+text prompt message returned by AddPrompt handlers.
type PromptMessageSpec struct {
	Role string // "user" or "assistant"
	Text string
}

// UserPrompt creates a user-role PromptMessageSpec.
func UserPrompt(text string) PromptMessageSpec {
	return PromptMessageSpec{Role: "user", Text: text}
}

// AssistantPrompt creates an assistant-role PromptMessageSpec.
func AssistantPrompt(text string) PromptMessageSpec {
	return PromptMessageSpec{Role: "assistant", Text: text}
}

// AddPrompt registers an MCP prompt template with Forest argument validation,
// scopes, guards, and interceptors.
func (s *Server) AddPrompt(
	name, description string,
	fn func(ctx context.Context, ec *ExecutionContext, args map[string]string) ([]PromptMessageSpec, error),
	opts ...PromptOption,
) {
	cfg := &promptConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(cfg)
		}
	}
	var guards []Guard
	if len(cfg.scopes) > 0 {
		guards = append(guards, RequireScopes(cfg.scopes...))
	}
	guards = append(guards, cfg.guards...)

	s.Server.AddPrompt(&sdk.Prompt{
		Name:        name,
		Title:       cfg.title,
		Description: description,
		Arguments:   cfg.args,
	}, func(ctx context.Context, req *sdk.GetPromptRequest) (*sdk.GetPromptResult, error) {
		ec := FromContext(ctx)
		if ec == nil {
			ec = extractExecutionContext(ctx, "prompts/get", req)
			ctx = WithExecutionContext(ctx, ec)
		}
		args := req.Params.Arguments
		if args == nil {
			args = map[string]string{}
		}
		for _, a := range cfg.args {
			if a.Required && strings.TrimSpace(args[a.Name]) == "" {
				return nil, fmt.Errorf("mcp: prompt %q missing required argument %q", name, a.Name)
			}
		}

		exec := func(c context.Context) (any, error) {
			if err := runGuardChain(c, ec, guards...); err != nil {
				return nil, err
			}
			return fn(c, ec, args)
		}
		out, err := runInterceptorChain(ctx, ec, cfg.interceptors, exec)
		if err != nil {
			return nil, err
		}
		specs := out.([]PromptMessageSpec)
		msgs := make([]*sdk.PromptMessage, 0, len(specs))
		for _, sp := range specs {
			role := sdk.Role(sp.Role)
			if role == "" {
				role = "user"
			}
			msgs = append(msgs, &sdk.PromptMessage{
				Role:    role,
				Content: &sdk.TextContent{Text: sp.Text},
			})
		}
		return &sdk.GetPromptResult{
			Description: description,
			Messages:    msgs,
		}, nil
	})
}

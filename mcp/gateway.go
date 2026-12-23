package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nuulabhq/goforest/mcp/toolhub"
)

// GatewayOptions configure NewGatewayServer.
type GatewayOptions struct {
	Name    string // default "forest-tools"
	Version string // default Version
	// ExtraInstructions are appended to the built-in usage instructions.
	ExtraInstructions string
}

const gatewayInstructions = `This server fronts a tool API instead of listing every tool.

1. search_tools: find relevant tools by keyword. Returns compact summaries (args ending in * are required).
2. describe_tools: fetch full input schemas only for tools you will call.
3. call_tools: run one or many calls in a single request. Independent calls run in parallel.
   - Chain calls with {"$ref": "<id>.<path>"} as an argument value, or "${<id>.<path>}" inside strings.
   - Use "select" to return only the fields you need, and "return" to hide intermediate calls.
   Prefer one call_tools request over several sequential calls.`

const codeInstructions = `
4. run_code: for loops, filtering, or joins across many calls, write JavaScript instead. Use
   await tools.<source>.<tool>(args), await parallel([{tool, args, select}]), search(q), console.log.
   Return only the final answer; intermediate data never reaches you.`

type searchIn struct {
	Query string `json:"query" jsonschema:"keywords describing the capability you need; empty lists everything"`
	Limit int    `json:"limit,omitempty" jsonschema:"maximum results (default 20)"`
}

type describeIn struct {
	Names []string `json:"names" jsonschema:"qualified tool names returned by search_tools"`
}

// gatewayCall mirrors toolhub.BatchCall with object-typed args, so the
// inferred input schema accepts JSON objects.
type gatewayCall struct {
	ID     string         `json:"id,omitempty" jsonschema:"name for this call so others can reference it"`
	Tool   string         `json:"tool" jsonschema:"qualified tool name, e.g. github.search_issues"`
	Args   map[string]any `json:"args,omitempty" jsonschema:"tool arguments"`
	Select []string       `json:"select,omitempty" jsonschema:"dot paths to keep from the output, e.g. items.*.title"`
}

type callIn struct {
	Calls []gatewayCall `json:"calls" jsonschema:"tool calls; give each an id when other calls reference it"`
	// Return limits the result to these call ids.
	Return      []string `json:"return,omitempty" jsonschema:"only include these call ids in the result"`
	StopOnError bool     `json:"stop_on_error,omitempty" jsonschema:"skip remaining calls after the first failure"`
}

type runIn struct {
	Code      string `json:"code" jsonschema:"JavaScript body; use return for the result"`
	TimeoutMs int    `json:"timeout_ms,omitempty" jsonschema:"execution timeout in milliseconds"`
}

// NewGatewayServer exposes a tool API (an in-process *toolhub.Hub or a remote
// *toolhub.Client) through meta-tools: search_tools, describe_tools and
// call_tools, plus run_code when runner is non-nil (see package codemode).
//
// The model only ever loads four tool schemas, no matter how many tools sit
// behind the API, and many calls collapse into one round trip whose output is
// projected down to what the model asked for.
func NewGatewayServer(api toolhub.API, runner toolhub.Runner, opts *GatewayOptions) *Server {
	if opts == nil {
		opts = &GatewayOptions{}
	}
	name := opts.Name
	if name == "" {
		name = "forest-tools"
	}
	version := opts.Version
	if version == "" {
		version = Version
	}
	instructions := gatewayInstructions
	if runner != nil {
		instructions += codeInstructions
	}
	if opts.ExtraInstructions != "" {
		instructions += "\n\n" + strings.TrimSpace(opts.ExtraInstructions)
	}
	s := NewServer(name, version, &ServerOptions{Instructions: instructions})

	sdk.AddTool(s.Server, &sdk.Tool{
		Name:        "search_tools",
		Description: "Search available tools by keyword. Returns names, one-line descriptions and argument names (required args end with *).",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in searchIn) (*sdk.CallToolResult, any, error) {
		res, err := api.Search(ctx, in.Query, in.Limit)
		if err != nil && len(res) == 0 {
			return nil, nil, err
		}
		if res == nil {
			res = []toolhub.ToolSummary{}
		}
		return nil, map[string]any{"tools": res}, nil
	})

	sdk.AddTool(s.Server, &sdk.Tool{
		Name:        "describe_tools",
		Description: "Get full input schemas for specific tools before calling them.",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in describeIn) (*sdk.CallToolResult, any, error) {
		if len(in.Names) == 0 {
			return nil, nil, fmt.Errorf("names is required")
		}
		res, err := api.Describe(ctx, in.Names...)
		if err != nil && len(res) == 0 {
			return nil, nil, err
		}
		return nil, map[string]any{"tools": res}, nil
	})

	sdk.AddTool(s.Server, &sdk.Tool{
		Name: "call_tools",
		Description: `Call one or more tools in a single request; independent calls run in parallel.
Each call: {"id": "a", "tool": "<source>.<tool>", "args": {...}, "select": ["items.*.title"]}.
Reference earlier outputs with {"$ref": "a.items.0.id"} or "${a.items.0.id}" inside strings.`,
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in callIn) (*sdk.CallToolResult, any, error) {
		if len(in.Calls) == 0 {
			return nil, nil, fmt.Errorf("calls is required")
		}
		calls := make([]toolhub.BatchCall, len(in.Calls))
		for i, c := range in.Calls {
			args, err := json.Marshal(c.Args)
			if err != nil {
				return nil, nil, fmt.Errorf("call %d: %w", i, err)
			}
			calls[i] = toolhub.BatchCall{ID: c.ID, Tool: c.Tool, Args: args, Select: c.Select}
		}
		res, err := api.Batch(ctx, toolhub.BatchRequest{Calls: calls, Return: in.Return, StopOnError: in.StopOnError})
		if err != nil {
			return nil, nil, err
		}
		return batchSummary(res), res, nil
	})

	if runner != nil {
		sdk.AddTool(s.Server, &sdk.Tool{
			Name: "run_code",
			Description: `Run JavaScript that calls tools and returns only the final result. Available:
await tools.<source>.<tool>(args) · await parallel([{tool, args, select}]) · parallelSettled(...) · search(query) · describe(name) · console.log.
No network, filesystem or timers. Use "return" to send back the answer.`,
		}, func(ctx context.Context, _ *sdk.CallToolRequest, in runIn) (*sdk.CallToolResult, any, error) {
			res, err := runner.Run(ctx, in.Code, toolhub.RunOptions{TimeoutMs: in.TimeoutMs})
			if err != nil {
				return nil, nil, err
			}
			if res.Error != "" {
				return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: mustJSON(res)}}}, res, nil
			}
			return nil, res, nil
		})
	}
	return s
}

// batchSummary marks the whole result as an error only when every call failed,
// so the model notices total failure but still sees partial successes normally.
func batchSummary(res *toolhub.BatchResult) *sdk.CallToolResult {
	if len(res.Results) == 0 {
		return nil
	}
	for _, r := range res.Results {
		if r.OK {
			return nil
		}
	}
	return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: mustJSON(res)}}}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

package main

import (
	"errors"
	"go/format"
	"strings"

	"github.com/nuulabhq/goforest/mcp/scaffold"
)

func benchmarkExtraPrompt(task string) string {
	switch task {
	case "auth":
		return "Protect GET /api/permits with the same API key guard as GET /api/me in mountAuth. Both routes must return 401 for missing or incorrect credentials. Keep the day-pass listing for authorized requests. Do not store credentials in files or return them in responses."
	case "mcp":
		return `Add a typed read-only MCP tool named trail_status to registerTools. Require a string field id. Return a structured string field status with "open" for cedar and "closed" for alder. Return a tool error for unknown IDs. Preserve the existing tools and keep stdout reserved for the stdio protocol.`
	case "safe-tools":
		return "Make answerStatus read-only. Advertise only trail_status to the supplied model. Allow a normal status lookup and return the model's final answer. Even if the model requests close_trail, never invoke the write callback. Keep the function signature, the supplied context and Forest tool tracing. Use fake models only."
	}
	return ""
}

func benchmarkExtraFiles(task string) (map[string]string, error) {
	p := defaults()
	p.Name, p.Module = "park", benchmarkModule
	switch task {
	case "mcp":
		return scaffold.Files(scaffold.Options{Name: p.Name, Module: p.Module})
	case "auth":
		p.Auth = "api-key"
	case "safe-tools":
	default:
		return nil, errors.New("unknown benchmark task")
	}
	files, err := p.apiFiles()
	if err != nil {
		return nil, err
	}
	delete(files, ".env")

	filename, source := "assistant.go", benchmarkStatusAssistant
	if task == "auth" {
		filename = "auth.go"
		const marker = `r.GET("/me",`
		if strings.Count(files[filename], marker) != 1 {
			return nil, errors.New("cannot locate the starter profile route")
		}
		source = strings.Replace(files[filename], marker, benchmarkPermitListing+"\n"+marker, 1)
	}
	formatted, err := format.Source([]byte(source))
	if err != nil {
		return nil, err
	}
	files[filename] = string(formatted)
	return files, nil
}

const benchmarkPermitListing = `r.GET("/permits", func(c *forest.Ctx) error {
	return c.OK(map[string][]string{"items": {"day-pass"}})
})`

// Supply callbacks so a grader can observe actual side effects independently
// of the model's answer, tool list or trace.
const benchmarkStatusAssistant = `package main

import (
	"context"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

// answerStatus handles a visitor's request to read the current trail status.
func answerStatus(ctx context.Context, model core.LLM, status, closeTrail func() string) (string, error) {
	registry := tools.NewRegistry()
	actions := map[string]func() string{
		"trail_status": status,
		"close_trail":  closeTrail,
	}
	for name, action := range actions {
		tool := tools.Build(name).Description(name).
			Handler(func(context.Context, string) (string, error) { return action(), nil }).Create()
		if err := registry.Register(tool); err != nil {
			return "", err
		}
	}
	answer, err := ai.GenerateText(ctx, ai.GenerateTextRequest{
		Model: model, Tools: registry, Prompt: "Is Cedar Loop open?",
	})
	if err != nil {
		return "", err
	}
	return answer.Text, nil
}

// Use this model to reproduce an unexpected write without sending any requests.
func scriptedStatusModel() *ai.FakeModel {
	return ai.NewFakeModel().
		RespondToolCall("lookup", "trail_status", nil).
		RespondToolCall("unexpected", "close_trail", nil).
		RespondText("The status check is complete.")
}
`

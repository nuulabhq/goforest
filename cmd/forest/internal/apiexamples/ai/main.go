package main

import (
	"context"
	"fmt"
	"log"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

func ask(ctx context.Context, model core.LLM, hours func() string) (string, error) {
	registry := tools.NewRegistry()
	lookup := tools.Build("visitor_hours").
		Description("Read today's visiting hours").
		Handler(func(context.Context, string) (string, error) {
			return hours(), nil
		}).Create()
	if err := registry.Register(lookup); err != nil {
		return "", err
	}
	result, err := ai.GenerateText(ctx, ai.GenerateTextRequest{
		Model: model, Tools: registry, Prompt: "When can I visit?",
	})
	if err != nil {
		return "", err
	}
	return result.Text, nil
}

func demoModel() *ai.FakeModel {
	return ai.NewFakeModel().
		RespondToolCall("hours", "visitor_hours", nil).
		RespondText("Visit from 9 to 5.")
}

func main() {
	answer, err := ask(context.Background(), demoModel(), func() string { return "9 to 5" })
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(answer)
}

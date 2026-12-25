# Structured output and validation

Turn a customer message into a typed support ticket and distinguish invalid JSON from valid data that violates your application rules.

## Extract an order and a support category

Start with the Go type the ticketing system needs. Describe each field for the model, then apply your business rules to the decoded value. Keep the authenticated account outside the generated object. The lookup of an order belonging to that account still happens in application code.

```go
package example

import (
	"context"
	"errors"
	"strings"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
)

type Ticket struct {
	Order    string `json:"order" description:"Order ID copied exactly from the message"`
	Category string `json:"category" enum:"shipment,returns"`
	Note     string `json:"note,omitempty"`
}

func Classify(ctx context.Context, model core.LLM, message string) (Ticket, error) {
	res, err := ai.GenerateObject(ctx, ai.GenerateObjectRequest[Ticket]{
		Model: model, SchemaName: "support_ticket",
		Instructions: "Extract the order and intent. Leave a missing order ID empty.",
		Prompt:       message, Options: []core.Option{core.WithMaxTokens(160)},
	})
	if err != nil {
		return Ticket{}, err
	}
	ticket := res.Object
	if strings.TrimSpace(ticket.Order) == "" {
		return Ticket{}, errors.New("ask for the order number")
	}
	if ticket.Category != "shipment" && ticket.Category != "returns" {
		return Ticket{}, errors.New("manual triage required")
	}
	return ticket, nil
}
```

A typical extraction for “Where is order A104?” has two fields.

```json
{"order":"A104","category":"shipment"}
```

Use the validated value to select an ordinary application path. A model-suggested order ID is still untrusted input.

```go
ticket, err := Classify(ctx, model, message)
if err != nil { return err }
order, err := customer.FindOrder(ctx, ticket.Order)
if err != nil { return err }
return inbox.Assign(ctx, order.ID, ticket.Category)
```

## Request a structured final step

[GenerateObject](/reference/ai#GenerateObject) is a good fit for a single extraction. To let the model retrieve a record first, attach [ObjectOutput](/reference/ai#ObjectOutput) to the ordinary text loop with a [tool registry](/docs/ai-workflows-mcp/tools). Use the same validation after decoding the final result.

```go
result, err := ai.GenerateText(ctx, ai.GenerateTextRequest{
    Model: model, Prompt: message, Tools: lookups, MaxSteps: 3,
    Output: ai.ObjectOutput[Ticket]("support_ticket"),
})
if err != nil { return err }
var ticket Ticket
if err := json.Unmarshal(result.RawJSON, &ticket); err != nil { return err }
```

Keep the schema name stable for the same shape and version it when consumers require an incompatible change. Persist only the fields the application needs from the validated result.

## Choose the contract before the prompt

A queue needs an order identifier, a category and an optional note. The queue should reject unknown categories even when the model returns syntactically valid JSON. Separate three responsibilities.

1. A Go type describes the fields your application expects.
2. The SDK derives a JSON schema and requests that shape from the model.
3. Application validation decides whether the decoded ticket can enter the queue.

[GenerateObject](/reference/ai#GenerateObject) handles the first two steps and decodes the final result. Its fields include the typed `Object`, the extracted JSON in `Raw` and the model's `Usage`. A nil error establishes successful decoding. It does not establish that the order exists, belongs to the caller or qualifies for the requested action.

## Test three kinds of output

Save `ticket_test.go` and run `go test -v /path/to/ticket_test.go` from the Forest checkout. The test includes a wrong JSON type and an unrecognized category. Each fails at a different layer.

```go
package example_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/ai"
)

type supportTicket struct {
	Order    string `json:"order" description:"Order ID copied from the message"`
	Category string `json:"category" enum:"shipment,returns"`
	Note     string `json:"note,omitempty"`
}

func (ticket supportTicket) validate() error {
	if strings.TrimSpace(ticket.Order) == "" {
		return errors.New("missing order")
	}
	switch ticket.Category {
	case "shipment", "returns":
		return nil
	default:
		return errors.New("unsupported category")
	}
}

func TestTicketExtraction(t *testing.T) {
	for _, tc := range []struct {
		name, response, outcome string
	}{
		{"valid", `{"order":"A104","category":"shipment"}`, "accept"},
		{"type mismatch", `{"order":104,"category":"shipment"}`, "decode"},
		{"unknown category", `{"order":"A104","category":"other"}`, "validate"},
		{"missing field", `{"category":"returns"}`, "validate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := ai.NewFakeModel().RespondText(tc.response)
			got, err := ai.GenerateObject(t.Context(), ai.GenerateObjectRequest[supportTicket]{
				Model: model, SchemaName: "support_ticket",
				Prompt: "Where is order A104?",
			})
			sent := model.LastCall()
			if sent == nil || sent.ResponseFormat == nil ||
				sent.ResponseFormat.Name != "support_ticket" || !sent.ResponseFormat.Strict {
				t.Fatal("missing strict ticket schema")
			}
			outcome := "accept"
			if err != nil {
				outcome = "decode"
			} else if got.Object.validate() != nil {
				outcome = "validate"
			}
			if outcome != tc.outcome {
				t.Fatalf("got %s, want %s", outcome, tc.outcome)
			}
		})
	}
}
```

All four cases should pass. A number cannot populate a Go string. A missing string, however, is decoded as its zero value. The fake deliberately bypasses provider enforcement, exposing the assumptions your handler would otherwise make about responses from a proxy or an older deployment.

## Inspect the generated schema

[BuildJSONSchema](/reference/ai#BuildJSONSchema) walks the Go type. For a quick inspection, marshal `ai.ObjectOutput[supportTicket]("support_ticket").Schema` with `json.MarshalIndent` in a test.

| Go declaration | Effect on the requested schema |
| --- | --- |
| Exported struct field | Adds a property and makes it required by default |
| `json:"note,omitempty"` | Renames the property and leaves it out of `required` |
| `json:"-"` or unexported field | Omits the field |
| `description:"..."` | Adds a description for the model |
| `enum:"shipment,returns"` | Splits the string at commas into allowed values |
| Slice or array | Builds an array schema with the element type |
| Map | Permits additional properties with the map value's shape |

Pointer types are unwrapped during schema generation. A pointer alone does not make a property optional. Use a deliberately small, acyclic transfer type. Objects with custom JSON marshalling may have a wire representation different from the reflected fields.

## Combine output with tools

For a lookup followed by extraction, pass [ObjectOutput](/reference/ai#ObjectOutput) to `GenerateTextRequest.Output` along with your registry. Inspect `StoppedBy` first. The general text API exposes `RawJSON` and an untyped `Output`. If the decoder cannot interpret the text, `Output` may be nil without a generation error. Decode the raw value explicitly before acting on it.

[ArrayOutput](/reference/ai#ArrayOutput) requests an object containing `elements`. [ChoiceOutput](/reference/ai#ChoiceOutput) requests a `result` field constrained to the supplied choices. Check membership locally when a choice controls a workflow transition.

## Treat partial objects as previews

[StreamObject](/reference/ai#StreamObject) can populate a UI while the response is in progress. Fields may still be missing from a partial snapshot. Wait for the final typed result and validate it before storing the ticket. Close the stream when leaving the page.

```bash
go test ./ai -run 'Test(GenerateObject_TypedSchema|StreamObject_Incremental|StreamObject_WaitWithoutReadingPartials)$' -v
```

For provider-specific differences compare [Gemini schema conversion](/docs/ai-workflows-mcp/gemini) and [Anthropic output adaptation](/docs/ai-workflows-mcp/anthropic).

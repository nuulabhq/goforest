package workflowkit

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// RegisterDemoActions registers simulated actions and event types for demos,
// docs and local development: nothing leaves the process. The browser
// package's mock adapter ships the same catalog.
func RegisterDemoActions(r *Registry) error {
	str := func(title string, extra ...map[string]any) map[string]any {
		s := map[string]any{"type": "string", "title": title}
		for _, e := range extra {
			for k, v := range e {
				s[k] = v
			}
		}
		return s
	}
	actions := []Action{
		{
			Kind: "email.send", Name: "Send email", Category: "Messaging", Icon: "mail",
			Description: "Send a transactional email to a contact.",
			Input: Schema{"type": "object", "required": []any{"to", "subject"}, "properties": map[string]any{
				"to":      str("To", map[string]any{"format": "email", "x-placeholder": "{{event.data.email}}"}),
				"subject": str("Subject", map[string]any{"minLength": 1}),
				"body":    str("Body", map[string]any{"x-widget": "textarea"}),
			}},
			Output: Schema{"type": "object", "properties": map[string]any{
				"message_id": str("Message id"), "accepted": map[string]any{"type": "boolean"},
			}},
			Handler: func(ctx context.Context, c *Call) (any, error) {
				return map[string]any{"message_id": "msg_" + randomID("", 6), "accepted": true}, nil
			},
		},
		{
			Kind: "slack.post", Name: "Post to Slack", Category: "Messaging", Icon: "slack",
			Description: "Post a message to a Slack channel.",
			Input: Schema{"type": "object", "required": []any{"channel", "text"}, "properties": map[string]any{
				"channel": str("Channel", map[string]any{"pattern": "^#[a-z0-9_-]+$", "x-placeholder": "#sales"}),
				"text":    str("Message", map[string]any{"x-widget": "textarea"}),
			}},
			Output: Schema{"type": "object", "properties": map[string]any{"ts": str("Message timestamp")}},
			Handler: func(ctx context.Context, c *Call) (any, error) {
				return map[string]any{"ts": fmt.Sprintf("%d.000100", time.Now().Unix())}, nil
			},
		},
		{
			Kind: "crm.tag", Name: "Tag contact", Category: "CRM", Icon: "tag",
			Description: "Add a tag to a contact in the CRM.",
			Input: Schema{"type": "object", "required": []any{"contact", "tag"}, "properties": map[string]any{
				"contact": str("Contact email", map[string]any{"x-placeholder": "{{event.data.email}}"}),
				"tag":     str("Tag", map[string]any{"enum": []any{"lead", "customer", "vip", "churn-risk"}}),
			}},
			Output: Schema{"type": "object", "properties": map[string]any{
				"tags": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}},
			Handler: func(ctx context.Context, c *Call) (any, error) {
				return map[string]any{"tags": []any{c.Input["tag"]}}, nil
			},
		},
		{
			Kind: "crm.score", Name: "Score lead", Category: "CRM", Icon: "chart",
			Description: "Compute a lead score from company size.",
			Input: Schema{"type": "object", "required": []any{"seats"}, "properties": map[string]any{
				"seats": map[string]any{"type": "integer", "title": "Seats", "minimum": 0},
			}},
			Output: Schema{"type": "object", "properties": map[string]any{
				"score": map[string]any{"type": "number"}, "tier": str("Tier"),
			}},
			Handler: func(ctx context.Context, c *Call) (any, error) {
				seats, _ := toNumber(normalize(c.Input["seats"]))
				tier := "smb"
				if seats >= 50 {
					tier = "enterprise"
				}
				return map[string]any{"score": seats * 1.5, "tier": tier}, nil
			},
		},
		{
			Kind: "ai.summarize", Name: "Summarize text", Category: "AI", Icon: "sparkles",
			Description: "Summarize text into one sentence (simulated).",
			Input: Schema{"type": "object", "required": []any{"text"}, "properties": map[string]any{
				"text": str("Text", map[string]any{"x-widget": "textarea"}),
			}},
			Output: Schema{"type": "object", "properties": map[string]any{"summary": str("Summary")}},
			Handler: func(ctx context.Context, c *Call) (any, error) {
				t := fmt.Sprint(c.Input["text"])
				if len(t) > 80 {
					t = t[:80] + "…"
				}
				return map[string]any{"summary": strings.TrimSpace(t)}, nil
			},
		},
		{
			Kind: "invoice.create", Name: "Create invoice", Category: "Billing", Icon: "credit-card",
			Description: "Create a draft invoice for a customer.",
			Input: Schema{"type": "object", "required": []any{"customer", "amount"}, "properties": map[string]any{
				"customer": str("Customer email"),
				"amount":   map[string]any{"type": "number", "title": "Amount", "minimum": 0},
				"currency": str("Currency", map[string]any{"enum": []any{"usd", "eur", "gbp"}, "default": "usd"}),
			}},
			Output: Schema{"type": "object", "properties": map[string]any{
				"invoice_id": str("Invoice id"), "total": map[string]any{"type": "number"},
			}},
			Handler: func(ctx context.Context, c *Call) (any, error) {
				return map[string]any{"invoice_id": "in_" + randomID("", 5), "total": c.Input["amount"]}, nil
			},
		},
	}
	for _, a := range actions {
		if err := r.Register(a); err != nil {
			return err
		}
	}
	events := []EventType{
		{Name: "user.signup", Description: "A user created an account", Schema: Schema{"type": "object", "properties": map[string]any{
			"email": str("Email"), "name": str("Name"),
			"plan":  str("Plan", map[string]any{"enum": []any{"free", "pro", "enterprise"}}),
			"seats": map[string]any{"type": "integer", "title": "Seats"},
		}}},
		{Name: "invoice.paid", Description: "An invoice was paid", Schema: Schema{"type": "object", "properties": map[string]any{
			"invoice_id": str("Invoice id"), "customer": str("Customer email"), "amount": map[string]any{"type": "number"},
		}}},
		{Name: "ticket.created", Description: "A support ticket was opened", Schema: Schema{"type": "object", "properties": map[string]any{
			"subject": str("Subject"), "body": str("Body"), "priority": str("Priority", map[string]any{"enum": []any{"low", "normal", "urgent"}}),
			"customer": map[string]any{"type": "object", "properties": map[string]any{"email": str("Email"), "name": str("Name")}},
		}}},
	}
	for _, e := range events {
		if err := r.RegisterEvent(e); err != nil {
			return err
		}
	}
	return nil
}

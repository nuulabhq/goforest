package webhook

import (
	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/queue"
	"github.com/nuulabhq/goforest/workflow"
)

type webhookController struct {
	handler *WebhookHandler
	prefix  string
}

func (c *webhookController) Routes(r *forest.Router) {
	prefix := c.prefix
	if prefix == "" {
		prefix = "/webhooks"
	}
	r.POST(prefix+"/*hook", c.handler).Summary("Inbound signed webhook").Tags("Webhooks")
}

// Module creates a global Forest WebhookModule providing *WebhookHandler
// (wired to queue.Queue and *workflow.Engine if present in DI) and mounting POST /webhooks/*hook.
func Module(secret string, prefix ...string) *forest.Module {
	pfx := "/webhooks"
	if len(prefix) > 0 && prefix[0] != "" {
		pfx = prefix[0]
	}
	return forest.NewModule("webhook").
		Global().
		SkipGlobalPrefix().
		Providers(forest.Factory(func(c *forest.Container) (*WebhookHandler, error) {
			q, _ := forest.Resolve[queue.Queue](c)
			eng, _ := forest.Resolve[*workflow.Engine](c)
			h := NewWebhookHandler(q, eng)
			if secret != "" {
				h.secret = secret
			}
			return h, nil
		})).
		Controllers(func(h *WebhookHandler) *webhookController {
			return &webhookController{handler: h, prefix: pfx}
		})
}

// Package workflowkit is the Forest Workflow Kit: workflows that the end
// users of a SaaS build themselves, in an embeddable editor, from actions
// the developer defines.
//
// The developer registers actions — Go functions (Registry.Register) or
// remote actions served by any HTTP app over a signed protocol
// (Kit.AddRemote, RemoteHandler, createActionHandler in
// @nuulab/workflow-kit/server) — and optionally the event types workflows
// can be triggered by. End users (tenants) build Definitions in the browser:
// a trigger (event with filter, cron, webhook or manual) and a graph of
// action, condition (if/else), parallel, delay and wait-for-event nodes.
// Inputs reference earlier data with templates such as {{event.data.email}}
// and {{steps.n2.output.id}}.
//
// Validate checks definitions (input schemas, references, cycles,
// structure, unreachable steps) and reports issues by node id for inline
// display. Runs execute durably on pkg/workflow's engine: every node is a
// memoized step whose output is persisted, so a run interrupted by a restart
// resumes where it stopped and a failed run can be retried from the failed
// node. Each run and node emits pkg/trace spans with workflow_kit.*
// attributes. Kit.Handler serves the REST + SSE API that the
// <forest-workflow-editor>, <forest-workflow-runs> and <forest-workflow-list>
// web components call, authorized by the API key or by short-lived tenant
// tokens (Kit.MintToken) that confine a browser to one tenant.
package workflowkit

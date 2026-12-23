package trace

// Attribute keys shared by Forest's instrumented packages. Using the same key
// everywhere lets the console search any trace by attr=run_id:..., and so on.
const (
	AttrRunID            = "run_id"             // workflow run id
	AttrWorkflow         = "workflow"           // workflow name
	AttrWorkflowID       = "workflow_id"        // workflow definition id
	AttrStep             = "step"               // workflow step name
	AttrStepType         = "step_type"          // action, condition, loop, parallel, await, ...
	AttrStepIndex        = "step_index"         // position of a top-level step
	AttrJobID            = "job_id"             // queue job id
	AttrJobType          = "job_type"           // queue job type
	AttrAttempt          = "attempt"            // 1-based attempt number (jobs, retries, gateway)
	AttrMaxRetries       = "max_retries"        // total attempts allowed
	AttrWorkerID         = "worker_id"          // queue worker id
	AttrAgentID          = "agent_id"           // agent id or name
	AttrTool             = "tool"               // tool name
	AttrProvider         = "provider"           // LLM provider
	AttrModel            = "model"              // model id
	AttrTokensIn         = "tokens_in"          // prompt tokens
	AttrTokensOut        = "tokens_out"         // completion tokens
	AttrCacheReadTokens  = "cache_read_tokens"  // prompt cache hit tokens
	AttrCacheWriteTokens = "cache_write_tokens" // prompt cache creation tokens
	AttrReasoningTokens  = "reasoning_tokens"   // model reasoning/thinking tokens
	AttrCostUSD          = "cost_usd"           // estimated cost in US dollars
	AttrLatencyMs        = "latency_ms"         // wall-clock latency of one call
	AttrIteration        = "iteration"          // agent loop iteration
	AttrError            = "error"              // error message on an attempt that failed

	AttrHTTPMethod = "http.method"
	AttrHTTPRoute  = "http.route"
	AttrHTTPPath   = "http.path"
	AttrHTTPStatus = "http.status"
	AttrHTTPBytes  = "http.bytes"
)

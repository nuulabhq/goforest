package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/core"
)

// AgentConfig configures Forest's hybrid Code + AI E2E Agent (inspired by e2e.com).
type AgentConfig struct {
	// CacheDir stores deterministic JSON replay caches (defaults to ".forest/e2e-cache").
	CacheDir string
	// StrictCache fails fast on cache miss or replay failure instead of invoking the LLM
	// (automatically enabled when FOREST_E2E_STRICT_CACHE=1 in CI).
	StrictCache bool
	// SelfHeal re-invokes the LLM to repair & refresh the cache if a cached replay breaks.
	SelfHeal bool
	// DisableCache forces fresh LLM planning on every Act call.
	DisableCache bool
	// MaxSteps bounds the number of actions the AI planner may emit per goal (default 10).
	MaxSteps int
}

// ActResult describes the outcome of an Agent.Act(goal) call.
type ActResult struct {
	Goal         string            `json:"goal"`
	FromCache    bool              `json:"from_cache"`
	SelfHealed   bool              `json:"self_healed"`
	Actions      []RecordedAction  `json:"actions"`
	LastResponse *Response         `json:"-"`
	Captured     map[string]string `json:"captured,omitempty"`
	Duration     time.Duration     `json:"duration_ns"`
}

// ExploreFinding records an anomaly discovered during exploratory QA.
type ExploreFinding struct {
	Method   string `json:"method"`
	Path     string `json:"path"`
	Status   int    `json:"status"`
	Severity string `json:"severity"` // "error" | "warning" | "info"
	Summary  string `json:"summary"`
}

// ExploreReport summarizes an Agent.Explore(goal) exploratory QA session.
type ExploreReport struct {
	Goal           string           `json:"goal"`
	RoutesVisited  int              `json:"routes_visited"`
	Actions        []RecordedAction `json:"actions"`
	Findings       []ExploreFinding `json:"findings,omitempty"`
	GeneratedTests string           `json:"generated_tests,omitempty"`
}

// Agent drives a live e2e.Suite using natural-language goals (Act), semantic AI
// assertions (Assert), and exploratory QA (Explore), backed by a deterministic
// zero-LLM replay cache for CI.
type Agent struct {
	suite *Suite
	llm   core.LLM
	cfg   AgentConfig
	cache *ReplayCache
	vars  map[string]string
}

// Agent creates a hybrid Code + AI E2E Agent attached to this Suite.
// Pass any Forest core.LLM (OpenAI, Anthropic, Gemini, Ollama, Gateway, or mock).
// In strict-cache CI mode, llm may even be nil as long as cached recordings exist.
func (s *Suite) Agent(llm core.LLM, cfg ...AgentConfig) *Agent {
	var c AgentConfig
	if len(cfg) > 0 {
		c = cfg[0]
	}
	if os.Getenv("FOREST_E2E_STRICT_CACHE") == "1" {
		c.StrictCache = true
	}
	if c.MaxSteps <= 0 {
		c.MaxSteps = 10
	}
	return &Agent{
		suite: s,
		llm:   llm,
		cfg:   c,
		cache: NewReplayCache(c.CacheDir),
		vars:  make(map[string]string),
	}
}

// Cache returns the agent's ReplayCache for direct inspection or invalidation.
func (a *Agent) Cache() *ReplayCache { return a.cache }

// Vars returns the captured variable map shared across sequential Act calls.
func (a *Agent) Vars() map[string]string { return a.vars }

// Act accomplishes a plain-English E2E goal against the live server.
//
// Workflow (inspired by e2e.com):
//  1. If a cached ReplayRecording exists for goal, replay its exact HTTP/GraphQL
//     actions deterministically with ZERO LLM calls.
//  2. If replay fails and SelfHeal is enabled (and StrictCache is false), ask the
//     LLM to re-plan using the failure context and refresh the cache on success.
//  3. On cache miss, fail fast if StrictCache is true; otherwise discover the live
//     API (OpenAPI/GraphQL SDL), plan actions via core.LLM, execute them, and save
//     the verified recording to the replay cache.
func (a *Agent) Act(ctx context.Context, goal string) *ActResult {
	a.suite.t.Helper()
	res, err := a.ActErr(ctx, goal)
	if err != nil {
		a.suite.t.Fatalf("e2e agent.Act(%q) failed: %v", goal, err)
	}
	return res
}

// ActErr is like Act but returns an error instead of failing testing.TB immediately.
func (a *Agent) ActErr(ctx context.Context, goal string) (*ActResult, error) {
	start := time.Now()
	var replayErr error

	// 1. Try deterministic zero-LLM replay cache first
	if !a.cfg.DisableCache {
		rec, hit, err := a.cache.Load(goal)
		if err != nil {
			return nil, err
		}
		if hit {
			lastResp, rErr := a.replayActions(rec.Actions)
			if rErr == nil {
				return &ActResult{
					Goal:         goal,
					FromCache:    true,
					Actions:      rec.Actions,
					LastResponse: lastResp,
					Captured:     cloneStringMap(a.vars),
					Duration:     time.Since(start),
				}, nil
			}
			replayErr = rErr
			if a.cfg.StrictCache || !a.cfg.SelfHeal {
				return nil, fmt.Errorf("cached replay failed (set SelfHeal=true to auto-repair): %w", rErr)
			}
		} else if a.cfg.StrictCache {
			return nil, fmt.Errorf("strict cache miss for goal %q (run locally without StrictCache to record)", goal)
		}
	}

	// 2. Plan actions using Forest core.LLM
	if a.llm == nil {
		return nil, fmt.Errorf("e2e agent requires a core.LLM to plan uncached goal %q", goal)
	}
	actions, err := a.planWithLLM(ctx, goal, replayErr)
	if err != nil {
		return nil, err
	}
	if len(actions) == 0 {
		return nil, fmt.Errorf("e2e agent planner returned 0 actions for goal %q", goal)
	}
	if len(actions) > a.cfg.MaxSteps {
		actions = actions[:a.cfg.MaxSteps]
	}

	// 3. Execute planned actions against the live server
	lastResp, err := a.replayActions(actions)
	if err != nil {
		return nil, fmt.Errorf("planned actions failed execution: %w", err)
	}

	// 4. Persist verified recording for zero-LLM CI replay
	if !a.cfg.DisableCache {
		if _, err := a.cache.Save(goal, actions); err != nil {
			return nil, fmt.Errorf("failed saving replay cache: %w", err)
		}
	}

	return &ActResult{
		Goal:         goal,
		FromCache:    false,
		SelfHealed:   replayErr != nil,
		Actions:      actions,
		LastResponse: lastResp,
		Captured:     cloneStringMap(a.vars),
		Duration:     time.Since(start),
	}, nil
}

// Assert evaluates a plain-English semantic assertion against any target (typically
// a *Response, JSON string, or struct) using core.LLM, returning structured pass/fail reasoning.
func (a *Agent) Assert(ctx context.Context, claim string, target any) {
	a.suite.t.Helper()
	passed, reason, err := a.AssertErr(ctx, claim, target)
	if err != nil {
		a.suite.t.Fatalf("e2e agent.Assert(%q) error: %v", claim, err)
	}
	if !passed {
		a.suite.t.Fatalf("e2e agent.Assert(%q) FAILED: %s", claim, reason)
	}
}

// AssertErr evaluates a semantic assertion and returns (passed, reasoning, err).
func (a *Agent) AssertErr(ctx context.Context, claim string, target any) (bool, string, error) {
	if a.llm == nil {
		return false, "", fmt.Errorf("e2e agent.Assert requires a core.LLM")
	}
	var snapshot string
	switch v := target.(type) {
	case *Response:
		snapshot = fmt.Sprintf("HTTP %d\nHeaders: %v\nBody: %s", v.Status, v.Headers, truncateStr(string(v.Body), 4000))
	case string:
		snapshot = truncateStr(v, 4000)
	default:
		b, _ := json.Marshal(v)
		snapshot = truncateStr(string(b), 4000)
	}

	prompt := fmt.Sprintf(`You are a strict QA verification judge. Evaluate whether the TARGET satisfies the CLAIM.
Return ONLY valid JSON: {"passed": true|false, "reasoning": "concise explanation"}.

CLAIM: %s

TARGET:
%s`, claim, snapshot)

	raw, err := a.llm.Generate(ctx, prompt)
	if err != nil {
		return false, "", err
	}
	var verdict struct {
		Passed    bool   `json:"passed"`
		Reasoning string `json:"reasoning"`
	}
	if err := decodeJSONBlock(raw, &verdict); err != nil {
		return false, "", fmt.Errorf("e2e agent.Assert invalid LLM JSON (%s): %w", raw, err)
	}
	return verdict.Passed, verdict.Reasoning, nil
}

// Explore runs an exploratory QA pass against the live server using the discovered
// OpenAPI spec / GraphQL SDL, collects 5xx/error findings, and generates ready-to-use Go E2E test code.
func (a *Agent) Explore(ctx context.Context, goal string) (*ExploreReport, error) {
	if a.llm == nil {
		return nil, fmt.Errorf("e2e agent.Explore requires a core.LLM")
	}
	actions, err := a.planWithLLM(ctx, "Exploratory QA: "+goal, nil)
	if err != nil {
		return nil, err
	}

	rep := &ExploreReport{
		Goal:    goal,
		Actions: actions,
	}
	visited := make(map[string]bool)
	for _, act := range actions {
		key := act.Method + " " + act.Path
		visited[key] = true
		resp, err := executeAction(a.suite, act, a.vars)
		if err != nil {
			status := 0
			if resp != nil {
				status = resp.Status
			}
			rep.Findings = append(rep.Findings, ExploreFinding{
				Method:   act.Method,
				Path:     act.Path,
				Status:   status,
				Severity: "error",
				Summary:  err.Error(),
			})
			continue
		}
		if resp.Status >= 500 {
			rep.Findings = append(rep.Findings, ExploreFinding{
				Method:   act.Method,
				Path:     act.Path,
				Status:   resp.Status,
				Severity: "error",
				Summary:  fmt.Sprintf("server returned %d: %s", resp.Status, truncateStr(string(resp.Body), 200)),
			})
		}
	}
	rep.RoutesVisited = len(visited)
	rep.GeneratedTests = ExportGoTest("TestExploredFlow", &ReplayRecording{Goal: goal, Actions: actions})
	return rep, nil
}

func (a *Agent) replayActions(actions []RecordedAction) (*Response, error) {
	var last *Response
	for i, act := range actions {
		resp, err := executeAction(a.suite, act, a.vars)
		if err != nil {
			return resp, fmt.Errorf("step %d (%s %s): %w", i+1, act.Method, act.Path, err)
		}
		last = resp
	}
	return last, nil
}

func (a *Agent) discoverAPIContext() string {
	var parts []string
	if resp, err := a.suite.Get("/openapi.json").DoErr(); err == nil && resp.Status == 200 {
		parts = append(parts, "OpenAPI 3.1 Spec:\n"+truncateStr(string(resp.Body), 6000))
	}
	if resp, err := a.suite.Get(a.suite.gqlPath + "/sdl").DoErr(); err == nil && resp.Status == 200 {
		parts = append(parts, "GraphQL SDL:\n"+truncateStr(string(resp.Body), 4000))
	}
	if len(parts) == 0 {
		return "No OpenAPI or GraphQL SDL discovered; infer standard REST endpoints from goal."
	}
	return strings.Join(parts, "\n\n")
}

func (a *Agent) planWithLLM(ctx context.Context, goal string, priorFailure error) ([]RecordedAction, error) {
	apiSpec := a.discoverAPIContext()
	var healNote string
	if priorFailure != nil {
		healNote = fmt.Sprintf("\nPREVIOUS CACHED REPLAY FAILED WITH:\n%v\nInspect the updated API spec and return a repaired action plan.\n", priorFailure)
	}

	prompt := fmt.Sprintf(`You are an E2E test planner for a Forest Go web application at %s.
Given the API schema and the user's goal, output ONLY valid JSON matching:
{"actions": [{"kind":"http"|"graphql","method":"GET|POST|PUT|PATCH|DELETE","path":"/api/...","headers":{},"body":{},"graphql_query":"","graphql_vars":{},"expected_status":200,"capture":{"var_name":"$.id"}}]}

Use {{var_name}} in subsequent paths/headers/bodies to reference captured variables.
%s
GOAL: %s

%s`, a.suite.BaseURL(), healNote, goal, apiSpec)

	raw, err := a.llm.Generate(ctx, prompt)
	if err != nil {
		return nil, err
	}
	var plan struct {
		Actions []RecordedAction `json:"actions"`
	}
	if err := decodeJSONBlock(raw, &plan); err != nil {
		return nil, fmt.Errorf("e2e agent planner returned invalid JSON (%s): %w", truncateStr(raw, 300), err)
	}
	return plan.Actions, nil
}

func decodeJSONBlock(raw string, dst any) error {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
		s = strings.TrimSpace(s)
	}
	return json.Unmarshal([]byte(s), dst)
}

func cloneStringMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

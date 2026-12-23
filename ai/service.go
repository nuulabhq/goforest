package ai

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/core"
)

// ModelConfig configures a named language model in an ai.Service registry,
// including per-model pricing, defaults, retries, timeouts, and fallback chains.
type ModelConfig struct {
	Model           core.LLM
	Pricing         *Pricing
	MaxOutputTokens int
	MaxSteps        int
	Timeout         time.Duration
	Temperature     *float64
	Retries         int
	RetryDelay      time.Duration
	Fallback        string
	Fallbacks       []string
	Guardrails      *Guardrails
	Budget          *Budget
}

// DefaultsConfig sets module-wide defaults that cascade beneath model-level
// and call-level overrides (call -> model -> module defaults).
type DefaultsConfig struct {
	Timeout         time.Duration
	MaxOutputTokens int
	MaxSteps        int
	Retries         int
	RetryDelay      time.Duration
	Temperature     *float64
	Guardrails      *Guardrails
	Budget          *Budget
}

// ModuleConfig configures ai.NewServiceWithConfig / ai.ModuleWithConfig.
type ModuleConfig struct {
	DefaultModel    string
	DefaultEmbedder string
	Models          map[string]ModelConfig
	EmbeddingModels map[string]core.Embedder
	Defaults        DefaultsConfig
}

// ModelUsageStats tracks cumulative invocations, fallbacks, tokens, and USD cost.
type ModelUsageStats struct {
	Calls       int64      `json:"calls"`
	Fallbacks   int64      `json:"fallbacks"`
	Errors      int64      `json:"errors"`
	Usage       core.Usage `json:"usage"`
	TotalCostUS float64    `json:"total_cost_usd"`
}

// Service exposes Forest's AI SDK capabilities as an injectable NestJS-style
// provider with named model/embedder registries, cascading settings, exact cost
// tracking, budget limits, retries, timeouts, and automatic model fallbacks.
type Service struct {
	Model      core.LLM
	Guardrails *Guardrails

	mu              sync.RWMutex
	defaultModel    string
	defaultEmbedder string
	models          map[string]ModelConfig
	embedders       map[string]core.Embedder
	defaults        DefaultsConfig
	stats           map[string]*ModelUsageStats
}

// NewService constructs an injectable *ai.Service wrapping a single default model.
func NewService(model core.LLM, guardrails ...*Guardrails) *Service {
	var g *Guardrails
	if len(guardrails) > 0 {
		g = guardrails[0]
	}
	cfg := ModuleConfig{
		DefaultModel: "default",
		Defaults:     DefaultsConfig{Guardrails: g},
	}
	if model != nil {
		cfg.Models = map[string]ModelConfig{
			"default": {Model: model, Guardrails: g},
		}
	}
	s := NewServiceWithConfig(cfg)
	s.Model = model
	s.Guardrails = g
	return s
}

// NewServiceWithConfig constructs an injectable *ai.Service with named models,
// named embedders, pricing, budgets, retries, timeouts, and fallback chains.
func NewServiceWithConfig(cfg ModuleConfig) *Service {
	defModel := cfg.DefaultModel
	if defModel == "" {
		defModel = "default"
	}
	defEmb := cfg.DefaultEmbedder
	if defEmb == "" {
		defEmb = "default"
	}
	s := &Service{
		Guardrails:      cfg.Defaults.Guardrails,
		defaultModel:    defModel,
		defaultEmbedder: defEmb,
		models:          make(map[string]ModelConfig, len(cfg.Models)),
		embedders:       make(map[string]core.Embedder, len(cfg.EmbeddingModels)),
		defaults:        cfg.Defaults,
		stats:           make(map[string]*ModelUsageStats),
	}
	for name, mc := range cfg.Models {
		s.models[name] = mc
	}
	for name, emb := range cfg.EmbeddingModels {
		s.embedders[name] = emb
	}
	if mc, ok := s.models[defModel]; ok {
		s.Model = s.wrapResilient(defModel)
		if s.Guardrails == nil {
			s.Guardrails = mc.Guardrails
		}
	} else if len(s.models) == 1 {
		for name, mc := range s.models {
			s.defaultModel = name
			s.Model = s.wrapResilient(name)
			if s.Guardrails == nil {
				s.Guardrails = mc.Guardrails
			}
		}
	}
	return s
}

// RegisterModel registers or replaces a named chat model in the service registry.
func (s *Service) RegisterModel(name string, cfg ModelConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.models == nil {
		s.models = make(map[string]ModelConfig)
	}
	s.models[name] = cfg
	if name == s.defaultModel || s.Model == nil {
		s.Model = s.wrapResilientLocked(name)
	}
}

// RegisterEmbedder registers or replaces a named embedding model in the registry.
func (s *Service) RegisterEmbedder(name string, emb core.Embedder) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.embedders == nil {
		s.embedders = make(map[string]core.Embedder)
	}
	s.embedders[name] = emb
}

// ModelNames returns the sorted list of registered chat model names.
func (s *Service) ModelNames() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := make([]string, 0, len(s.models))
	for k := range s.models {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// EmbedderNames returns the sorted list of registered embedding model names.
func (s *Service) EmbedderNames() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := make([]string, 0, len(s.embedders))
	for k := range s.embedders {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// ModelByName returns a resilience-wrapped core.LLM (with timeout, retries, and
// fallbacks) for the named model (or the default model when name is "").
func (s *Service) ModelByName(name string) (core.LLM, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if name == "" {
		name = s.defaultModel
	}
	if _, ok := s.models[name]; !ok {
		if s.Model != nil && name == s.defaultModel {
			return s.Model, nil
		}
		return nil, fmt.Errorf("ai: model %q not registered", name)
	}
	return s.wrapResilientLocked(name), nil
}

// EmbedderByName returns the named embedding model (or the default when name is "").
func (s *Service) EmbedderByName(name string) (core.Embedder, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if name == "" {
		name = s.defaultEmbedder
	}
	emb, ok := s.embedders[name]
	if !ok || emb == nil {
		return nil, fmt.Errorf("ai: embedding model %q not registered", name)
	}
	return emb, nil
}

// Stats returns a snapshot of usage, fallbacks, errors, and USD spend per model name.
func (s *Service) Stats() map[string]ModelUsageStats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]ModelUsageStats, len(s.stats))
	for k, v := range s.stats {
		out[k] = *v
	}
	return out
}

func (s *Service) recordStats(name string, usage core.Usage, cost float64, fallback bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.stats[name]
	if !ok {
		st = &ModelUsageStats{}
		s.stats[name] = st
	}
	st.Calls++
	if fallback {
		st.Fallbacks++
	}
	if err != nil {
		st.Errors++
	}
	st.Usage = st.Usage.Add(usage)
	st.TotalCostUS += cost
}

// ServiceGenerateRequest extends GenerateTextRequest with a named model selector
// so callers can invoke svc.GenerateText(ctx, ServiceGenerateRequest{ModelName: "fast", ...}).
type ServiceGenerateRequest struct {
	ModelName string
	GenerateTextRequest
}

func (s *Service) resolveGenerateRequest(req ServiceGenerateRequest) (GenerateTextRequest, string, error) {
	out := req.GenerateTextRequest
	name := req.ModelName
	if name == "" {
		name = s.defaultModel
	}

	s.mu.RLock()
	mc, hasModel := s.models[name]
	defs := s.defaults
	s.mu.RUnlock()

	if out.Model == nil {
		if hasModel {
			out.Model = s.wrapResilient(name)
		} else if s.Model != nil && (req.ModelName == "" || req.ModelName == s.defaultModel) {
			out.Model = s.Model
		} else {
			return out, name, fmt.Errorf("ai: model %q not registered", name)
		}
	}

	// Cascade: call -> model -> module defaults
	if out.Guardrails == nil {
		if mc.Guardrails != nil {
			out.Guardrails = mc.Guardrails
		} else if defs.Guardrails != nil {
			out.Guardrails = defs.Guardrails
		} else if s.Guardrails != nil {
			out.Guardrails = s.Guardrails
		}
	}
	if out.Pricing == nil && mc.Pricing != nil {
		out.Pricing = mc.Pricing
	}
	if out.Budget == nil {
		if mc.Budget != nil {
			out.Budget = mc.Budget
		} else if defs.Budget != nil {
			out.Budget = defs.Budget
		}
	}
	if out.MaxSteps == 0 {
		if mc.MaxSteps > 0 {
			out.MaxSteps = mc.MaxSteps
		} else if defs.MaxSteps > 0 {
			out.MaxSteps = defs.MaxSteps
		}
	}

	var extraOpts []core.Option
	maxOut := mc.MaxOutputTokens
	if maxOut == 0 {
		maxOut = defs.MaxOutputTokens
	}
	if maxOut > 0 {
		extraOpts = append(extraOpts, core.WithMaxTokens(maxOut))
	}
	temp := mc.Temperature
	if temp == nil {
		temp = defs.Temperature
	}
	if temp != nil {
		extraOpts = append(extraOpts, core.WithTemperature(*temp))
	}
	if len(extraOpts) > 0 {
		// Prepend defaults so explicit call-level Options override them.
		out.Options = append(extraOpts, out.Options...)
	}

	return out, name, nil
}

// GenerateText runs a text/tool/structured generation using the service's named
// model registry, cascading defaults, resilience policies, and pricing/budget tracking.
func (s *Service) GenerateText(ctx context.Context, req ServiceGenerateRequest) (*GenerateTextResult, error) {
	resolved, name, err := s.resolveGenerateRequest(req)
	if err != nil {
		return nil, err
	}
	res, err := GenerateText(ctx, resolved)
	if res != nil {
		s.recordStats(name, res.Usage, res.CostUSD, false, err)
	} else if err != nil {
		s.recordStats(name, core.Usage{}, 0, false, err)
	}
	return res, err
}

// StreamText streams a generation using the service's named model registry and defaults.
func (s *Service) StreamText(ctx context.Context, req ServiceGenerateRequest) (*StreamTextResult, error) {
	resolved, _, err := s.resolveGenerateRequest(req)
	if err != nil {
		return nil, err
	}
	return StreamText(ctx, resolved)
}

// Embed generates a single embedding vector using a named embedding model (or default).
func (s *Service) Embed(ctx context.Context, modelName, value string, dimensions ...int) (*EmbedResult, error) {
	emb, err := s.EmbedderByName(modelName)
	if err != nil {
		return nil, err
	}
	dim := 0
	if len(dimensions) > 0 {
		dim = dimensions[0]
	}
	return Embed(ctx, EmbedRequest{Model: emb, Value: value, Dimensions: dim})
}

// EmbedMany generates batch embedding vectors using a named embedding model (or default).
func (s *Service) EmbedMany(ctx context.Context, modelName string, values []string, dimensions ...int) (*EmbedManyResult, error) {
	emb, err := s.EmbedderByName(modelName)
	if err != nil {
		return nil, err
	}
	dim := 0
	if len(dimensions) > 0 {
		dim = dimensions[0]
	}
	return EmbedMany(ctx, EmbedManyRequest{Model: emb, Values: values, Dimensions: dim})
}

// GenerateObjectWithService generates a typed Go struct T via an injectable *ai.Service.
func GenerateObjectWithService[T any](ctx context.Context, svc *Service, modelName string, req GenerateObjectRequest[T]) (*ObjectResult[T], error) {
	if svc == nil {
		return nil, errors.New("ai: service is required")
	}
	if req.Model == nil {
		m, err := svc.ModelByName(modelName)
		if err != nil {
			return nil, err
		}
		req.Model = m
	}
	return GenerateObject[T](ctx, req)
}

/* ───────────────────────── Resilience Wrapper ───────────────────────── */

func (s *Service) wrapResilient(name string) core.LLM {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.wrapResilientLocked(name)
}

func (s *Service) wrapResilientLocked(name string) core.LLM {
	return &resilientLLM{svc: s, name: name}
}

type resilientLLM struct {
	svc  *Service
	name string
}

func (r *resilientLLM) chain() []string {
	r.svc.mu.RLock()
	defer r.svc.mu.RUnlock()

	visited := map[string]bool{}
	var order []string
	var walk func(n string)
	walk = func(n string) {
		if n == "" || visited[n] {
			return
		}
		mc, ok := r.svc.models[n]
		if !ok || mc.Model == nil {
			return
		}
		visited[n] = true
		order = append(order, n)
		if mc.Fallback != "" {
			walk(mc.Fallback)
		}
		for _, fb := range mc.Fallbacks {
			walk(fb)
		}
	}
	walk(r.name)
	return order
}

func (r *resilientLLM) configFor(name string) (ModelConfig, DefaultsConfig) {
	r.svc.mu.RLock()
	defer r.svc.mu.RUnlock()
	return r.svc.models[name], r.svc.defaults
}

func effectiveRetryPolicy(mc ModelConfig, defs DefaultsConfig) (retries int, delay time.Duration, timeout time.Duration) {
	retries = mc.Retries
	if retries == 0 {
		retries = defs.Retries
	}
	delay = mc.RetryDelay
	if delay == 0 {
		delay = defs.RetryDelay
	}
	if delay == 0 {
		delay = 50 * time.Millisecond
	}
	timeout = mc.Timeout
	if timeout == 0 {
		timeout = defs.Timeout
	}
	return retries, delay, timeout
}

func runWithResilience[T any](
	ctx context.Context,
	r *resilientLLM,
	call func(callCtx context.Context, model core.LLM) (T, error),
) (T, error) {
	var zero T
	candidates := r.chain()
	if len(candidates) == 0 {
		return zero, fmt.Errorf("ai: model %q not registered", r.name)
	}
	var lastErr error
	for ci, cand := range candidates {
		mc, defs := r.configFor(cand)
		if mc.Model == nil {
			continue
		}
		retries, delay, timeout := effectiveRetryPolicy(mc, defs)
		for attempt := 0; attempt <= retries; attempt++ {
			if ctx.Err() != nil {
				return zero, ctx.Err()
			}
			callCtx := ctx
			var cancel context.CancelFunc
			if timeout > 0 {
				callCtx, cancel = context.WithTimeout(ctx, timeout)
			}
			out, err := call(callCtx, mc.Model)
			if cancel != nil {
				cancel()
			}
			if err == nil {
				if ci > 0 {
					r.svc.recordStats(r.name, core.Usage{}, 0, true, nil)
				}
				return out, nil
			}
			lastErr = err
			if ctx.Err() != nil {
				return zero, ctx.Err()
			}
			if attempt < retries {
				backoff := delay * time.Duration(1<<attempt)
				if backoff > 2*time.Second {
					backoff = 2 * time.Second
				}
				timer := time.NewTimer(backoff)
				select {
				case <-ctx.Done():
					timer.Stop()
					return zero, ctx.Err()
				case <-timer.C:
				}
			}
		}
	}
	return zero, lastErr
}

func (r *resilientLLM) Generate(ctx context.Context, prompt string, opts ...core.Option) (string, error) {
	return runWithResilience(ctx, r, func(c context.Context, m core.LLM) (string, error) {
		return m.Generate(c, prompt, opts...)
	})
}

func (r *resilientLLM) GenerateChat(ctx context.Context, messages []core.Message, opts ...core.Option) (string, error) {
	return runWithResilience(ctx, r, func(c context.Context, m core.LLM) (string, error) {
		return m.GenerateChat(c, messages, opts...)
	})
}

func (r *resilientLLM) Stream(ctx context.Context, prompt string, opts ...core.Option) (<-chan string, error) {
	return runWithResilience(ctx, r, func(c context.Context, m core.LLM) (<-chan string, error) {
		return m.Stream(c, prompt, opts...)
	})
}

func (r *resilientLLM) StreamChat(ctx context.Context, messages []core.Message, opts ...core.Option) (<-chan string, error) {
	return runWithResilience(ctx, r, func(c context.Context, m core.LLM) (<-chan string, error) {
		return m.StreamChat(c, messages, opts...)
	})
}

func (r *resilientLLM) GenerateWithTools(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	return runWithResilience(ctx, r, func(c context.Context, m core.LLM) (*core.ModelResponse, error) {
		if tl, ok := m.(core.ToolLLM); ok {
			return tl.GenerateWithTools(c, req)
		}
		msgs := make([]core.Message, 0, len(req.Messages)+1)
		if req.System != "" {
			msgs = append(msgs, core.Message{Role: core.RoleSystem, Content: req.System})
		}
		for _, cm := range req.Messages {
			msgs = append(msgs, core.Message{Role: cm.Role, Content: cm.Content, Parts: cm.Parts})
		}
		text, err := m.GenerateChat(c, msgs)
		if err != nil {
			return nil, err
		}
		return &core.ModelResponse{Text: text, FinishReason: "stop"}, nil
	})
}

func (r *resilientLLM) StreamWithTools(ctx context.Context, req core.ModelRequest) (<-chan core.ModelStreamEvent, error) {
	return runWithResilience(ctx, r, func(c context.Context, m core.LLM) (<-chan core.ModelStreamEvent, error) {
		if ts, ok := m.(core.ToolStreamer); ok {
			return ts.StreamWithTools(c, req)
		}
		// Fallback to synchronous GenerateWithTools wrapped into a single-event stream
		// so resilience/fallback chains still work seamlessly during streaming calls.
		var resp *core.ModelResponse
		var err error
		if tl, ok := m.(core.ToolLLM); ok {
			resp, err = tl.GenerateWithTools(c, req)
		} else {
			msgs := make([]core.Message, 0, len(req.Messages)+1)
			if req.System != "" {
				msgs = append(msgs, core.Message{Role: core.RoleSystem, Content: req.System})
			}
			for _, cm := range req.Messages {
				msgs = append(msgs, core.Message{Role: cm.Role, Content: cm.Content, Parts: cm.Parts})
			}
			var text string
			text, err = m.GenerateChat(c, msgs)
			if err == nil {
				resp = &core.ModelResponse{Text: text, FinishReason: "stop"}
			}
		}
		if err != nil {
			return nil, err
		}
		ch := make(chan core.ModelStreamEvent, 2)
		if resp.Text != "" {
			ch <- core.ModelStreamEvent{TextDelta: resp.Text}
		}
		ch <- core.ModelStreamEvent{Response: resp}
		close(ch)
		return ch, nil
	})
}

package workflowkit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// HandlerPrefix is where pkg/api mounts the kit API.
const HandlerPrefix = "/api/workflow-kit"

// Handler serves the kit's REST + SSE API. Mount it at /api/workflow-kit
// (paths with or without the prefix are accepted). Callers authenticate with
// the API key (enforced by the surrounding server; full access, tenant given
// by ?tenant_id=, the X-Forest-Tenant header or the body) or with a tenant
// token (Authorization: Bearer gfwk_...; access limited to that tenant and
// the token's scopes).
//
//	GET    /actions                       → {actions, events}
//	GET    /workflows                     → {workflows}
//	POST   /workflows                     → 201 {workflow, issues}
//	POST   /workflows/validate            {definition} → {valid, issues, variables}
//	POST   /workflows/test                {workflow, event, skip_delays} → 201 {run}
//	GET    /workflows/{id}                PUT /workflows/{id}   DELETE /workflows/{id}
//	POST   /workflows/{id}/enable | /disable | /duplicate
//	POST   /workflows/{id}/run            {data} → 201 {run}
//	GET    /runs?workflow_id=&status=&limit=&before=   → {runs, next_before}
//	GET    /runs/{id}                     POST /runs/{id}/cancel   POST /runs/{id}/retry {from_start}
//	POST   /events                        {name, data, id?} → 202 {event_id, runs, resumed}
//	GET    /stream?workflow_id=&run_id=   server-sent events (Update JSON per frame)
//	POST   /hooks/{token}                 webhook trigger (no auth: the token is the credential)
//
// API key only: POST /tokens, GET|POST /remotes, POST /remotes/{id}/sync,
// DELETE /remotes/{id}, GET /tenants.
func (k *Kit) Handler() http.Handler {
	h := &kitAPI{k: k}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /actions", h.actions)
	mux.HandleFunc("GET /workflows", h.listWorkflows)
	mux.HandleFunc("POST /workflows", h.createWorkflow)
	mux.HandleFunc("POST /workflows/validate", h.validate)
	mux.HandleFunc("POST /workflows/test", h.testRun)
	mux.HandleFunc("GET /workflows/{id}", h.getWorkflow)
	mux.HandleFunc("PUT /workflows/{id}", h.updateWorkflow)
	mux.HandleFunc("DELETE /workflows/{id}", h.deleteWorkflow)
	mux.HandleFunc("POST /workflows/{id}/enable", h.enable(true))
	mux.HandleFunc("POST /workflows/{id}/disable", h.enable(false))
	mux.HandleFunc("POST /workflows/{id}/duplicate", h.duplicate)
	mux.HandleFunc("POST /workflows/{id}/run", h.runWorkflow)
	mux.HandleFunc("GET /runs", h.listRuns)
	mux.HandleFunc("GET /runs/{id}", h.getRun)
	mux.HandleFunc("POST /runs/{id}/cancel", h.cancelRun)
	mux.HandleFunc("POST /runs/{id}/retry", h.retryRun)
	mux.HandleFunc("POST /events", h.sendEvent)
	mux.HandleFunc("GET /stream", h.stream)
	mux.HandleFunc("POST /hooks/{token}", h.webhook)
	mux.HandleFunc("POST /tokens", h.mintToken)
	mux.HandleFunc("GET /remotes", h.listRemotes)
	mux.HandleFunc("POST /remotes", h.addRemote)
	mux.HandleFunc("POST /remotes/{id}/sync", h.syncRemote)
	mux.HandleFunc("DELETE /remotes/{id}", h.deleteRemote)
	mux.HandleFunc("GET /tenants", h.tenants)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "not_found", "no route for "+r.Method+" "+r.URL.Path)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if rest, ok := strings.CutPrefix(r.URL.Path, HandlerPrefix); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			r2 := r.Clone(r.Context())
			r2.URL.Path = rest
			r2.URL.RawPath = ""
			r = r2
		}
		if r.URL.Path != "/stream" {
			w.Header().Set("Cache-Control", "no-store")
		}
		mux.ServeHTTP(w, r)
	})
}

type kitAPI struct{ k *Kit }

const maxBody = 1 << 20

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"error": msg, "code": code})
}

func writeKitErr(w http.ResponseWriter, err error) {
	var ve *ValidationError
	switch {
	case errors.As(err, &ve):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": ve.Message, "code": "invalid_workflow", "issues": ve.Issues})
	case errors.Is(err, ErrInvalidToken):
		writeErr(w, http.StatusUnauthorized, "invalid_token", err.Error())
	case errors.Is(err, ErrForbidden):
		writeErr(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrConflict):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, ErrValidation):
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, ErrBusy):
		writeErr(w, http.StatusTooManyRequests, "busy", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(v)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: invalid JSON body: %v", ErrValidation, err)
	}
	return nil
}

// caller identifies who is calling: a tenant (token) or an admin (API key).
type caller struct {
	claims *Claims
}

func (c caller) admin() bool { return c.claims == nil }

// who authenticates a tenant token if one is presented. Requests without one
// were authenticated by the surrounding server (API key or console session).
func (h *kitAPI) who(r *http.Request) (caller, error) {
	if c := ClaimsFrom(r.Context()); c != nil {
		return caller{claims: c}, nil
	}
	if tok := bearer(r); IsTenantToken(tok) {
		c, err := h.k.VerifyToken(tok)
		if err != nil {
			return caller{}, err
		}
		return caller{claims: c}, nil
	}
	return caller{}, nil
}

// tenant resolves the tenant a request acts on. explicit is a tenant id from
// the body. Tenant-token callers may only name their own tenant. required
// makes a missing tenant an error for admins.
func (h *kitAPI) tenant(w http.ResponseWriter, r *http.Request, scope, explicit string, required bool) (string, caller, bool) {
	c, err := h.who(r)
	if err != nil {
		writeKitErr(w, err)
		return "", c, false
	}
	asked := explicit
	if asked == "" {
		asked = r.URL.Query().Get("tenant_id")
	}
	if asked == "" {
		asked = r.Header.Get("X-Forest-Tenant")
	}
	if !c.admin() {
		if asked != "" && asked != c.claims.Tenant {
			writeErr(w, http.StatusForbidden, "forbidden", "this token is for another tenant")
			return "", c, false
		}
		if scope != "" && !c.claims.Has(scope) {
			writeErr(w, http.StatusForbidden, "forbidden", "this token lacks the "+scope+" scope")
			return "", c, false
		}
		return c.claims.Tenant, c, true
	}
	if asked != "" && !ValidTenantID(asked) {
		writeErr(w, http.StatusBadRequest, "invalid_request", "invalid tenant_id")
		return "", c, false
	}
	if required && asked == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "tenant_id is required")
		return "", c, false
	}
	return asked, c, true
}

func (h *kitAPI) adminOnly(w http.ResponseWriter, r *http.Request) bool {
	c, err := h.who(r)
	if err != nil {
		writeKitErr(w, err)
		return false
	}
	if !c.admin() {
		writeErr(w, http.StatusForbidden, "forbidden", "this endpoint requires the API key")
		return false
	}
	return true
}

func (h *kitAPI) actions(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := h.tenant(w, r, ScopeRead, "", false); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"actions": h.k.reg.List(), "events": h.k.reg.Events()})
}

func (h *kitAPI) listWorkflows(w http.ResponseWriter, r *http.Request) {
	tenant, _, ok := h.tenant(w, r, ScopeRead, "", false)
	if !ok {
		return
	}
	wfs, err := h.k.ListWorkflows(r.Context(), tenant)
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"workflows": wfs})
}

func (h *kitAPI) createWorkflow(w http.ResponseWriter, r *http.Request) {
	var d Definition
	if err := decode(w, r, &d); err != nil {
		writeKitErr(w, err)
		return
	}
	tenant, _, ok := h.tenant(w, r, ScopeWrite, d.TenantID, true)
	if !ok {
		return
	}
	res, err := h.k.CreateWorkflow(r.Context(), tenant, &d)
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (h *kitAPI) getWorkflow(w http.ResponseWriter, r *http.Request) {
	tenant, _, ok := h.tenant(w, r, ScopeRead, "", false)
	if !ok {
		return
	}
	d, err := h.k.GetWorkflow(r.Context(), tenant, r.PathValue("id"))
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"workflow": d, "issues": h.k.Validate(d)})
}

func (h *kitAPI) updateWorkflow(w http.ResponseWriter, r *http.Request) {
	var d Definition
	if err := decode(w, r, &d); err != nil {
		writeKitErr(w, err)
		return
	}
	tenant, _, ok := h.tenant(w, r, ScopeWrite, d.TenantID, false)
	if !ok {
		return
	}
	d.ID = r.PathValue("id")
	res, err := h.k.UpdateWorkflow(r.Context(), tenant, &d)
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *kitAPI) deleteWorkflow(w http.ResponseWriter, r *http.Request) {
	tenant, _, ok := h.tenant(w, r, ScopeWrite, "", false)
	if !ok {
		return
	}
	if err := h.k.DeleteWorkflow(r.Context(), tenant, r.PathValue("id")); err != nil {
		writeKitErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *kitAPI) enable(on bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tenant, _, ok := h.tenant(w, r, ScopeWrite, "", false)
		if !ok {
			return
		}
		res, err := h.k.SetEnabled(r.Context(), tenant, r.PathValue("id"), on)
		if err != nil {
			writeKitErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	}
}

func (h *kitAPI) duplicate(w http.ResponseWriter, r *http.Request) {
	tenant, _, ok := h.tenant(w, r, ScopeWrite, "", false)
	if !ok {
		return
	}
	res, err := h.k.DuplicateWorkflow(r.Context(), tenant, r.PathValue("id"))
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (h *kitAPI) validate(w http.ResponseWriter, r *http.Request) {
	var d Definition
	if err := decode(w, r, &d); err != nil {
		writeKitErr(w, err)
		return
	}
	if _, _, ok := h.tenant(w, r, ScopeRead, "", false); !ok {
		return
	}
	h.k.prepare(&d)
	issues := h.k.Validate(&d)
	if issues == nil {
		issues = []Issue{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"valid": !HasErrors(issues), "issues": issues, "variables": Variables(&d, h.k.reg)})
}

func (h *kitAPI) testRun(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Workflow   *Definition    `json:"workflow"`
		Event      *Event         `json:"event"`
		Data       map[string]any `json:"data"`
		SkipDelays *bool          `json:"skip_delays"`
	}
	if err := decode(w, r, &body); err != nil {
		writeKitErr(w, err)
		return
	}
	if body.Workflow == nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", "workflow is required")
		return
	}
	tenant, _, ok := h.tenant(w, r, ScopeRun, body.Workflow.TenantID, true)
	if !ok {
		return
	}
	ev := body.Event
	if ev == nil {
		ev = &Event{Data: body.Data}
	}
	skip := body.SkipDelays == nil || *body.SkipDelays
	run, err := h.k.TestRun(r.Context(), tenant, body.Workflow, ev, TestOptions{SkipDelays: skip})
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"run": run})
}

func (h *kitAPI) runWorkflow(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Data map[string]any `json:"data"`
	}
	if err := decode(w, r, &body); err != nil {
		writeKitErr(w, err)
		return
	}
	tenant, _, ok := h.tenant(w, r, ScopeRun, "", false)
	if !ok {
		return
	}
	run, err := h.k.RunWorkflow(r.Context(), tenant, r.PathValue("id"), body.Data)
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"run": run})
}

func (h *kitAPI) listRuns(w http.ResponseWriter, r *http.Request) {
	tenant, _, ok := h.tenant(w, r, ScopeRead, "", false)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := RunFilter{TenantID: tenant, WorkflowID: q.Get("workflow_id"), Status: q.Get("status")}
	if l, err := strconv.Atoi(q.Get("limit")); err == nil {
		f.Limit = l
	}
	if b := q.Get("before"); b != "" {
		t, err := time.Parse(time.RFC3339Nano, b)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid_request", "before must be an RFC 3339 time")
			return
		}
		f.Before = t
	}
	runs, err := h.k.ListRuns(r.Context(), f)
	if err != nil {
		writeKitErr(w, err)
		return
	}
	resp := map[string]any{"runs": runs}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if len(runs) == limit && len(runs) > 0 {
		resp["next_before"] = runs[len(runs)-1].StartedAt.Format(time.RFC3339Nano)
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *kitAPI) getRun(w http.ResponseWriter, r *http.Request) {
	tenant, _, ok := h.tenant(w, r, ScopeRead, "", false)
	if !ok {
		return
	}
	run, err := h.k.GetRun(r.Context(), tenant, r.PathValue("id"))
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run})
}

func (h *kitAPI) cancelRun(w http.ResponseWriter, r *http.Request) {
	tenant, _, ok := h.tenant(w, r, ScopeRun, "", false)
	if !ok {
		return
	}
	run, err := h.k.CancelRun(r.Context(), tenant, r.PathValue("id"))
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run})
}

func (h *kitAPI) retryRun(w http.ResponseWriter, r *http.Request) {
	var opts RetryOptions
	if err := decode(w, r, &opts); err != nil {
		writeKitErr(w, err)
		return
	}
	tenant, _, ok := h.tenant(w, r, ScopeRun, "", false)
	if !ok {
		return
	}
	run, err := h.k.RetryRun(r.Context(), tenant, r.PathValue("id"), opts)
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"run": run})
}

func (h *kitAPI) sendEvent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Event
		TenantID string `json:"tenant_id"`
	}
	if err := decode(w, r, &body); err != nil {
		writeKitErr(w, err)
		return
	}
	tenant, _, ok := h.tenant(w, r, ScopeRun, body.TenantID, true)
	if !ok {
		return
	}
	res, err := h.k.SendEvent(r.Context(), tenant, body.Event)
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (h *kitAPI) webhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "body too large")
		return
	}
	data := map[string]any{}
	if len(strings.TrimSpace(string(body))) > 0 {
		var v any
		if err := json.Unmarshal(body, &v); err != nil {
			data["body"] = string(body)
		} else if m, ok := v.(map[string]any); ok {
			data = m
		} else {
			data["body"] = v
		}
	}
	run, err := h.k.TriggerWebhook(r.Context(), r.PathValue("token"), data)
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"run_id": run.ID})
}

func (h *kitAPI) stream(w http.ResponseWriter, r *http.Request) {
	tenant, _, ok := h.tenant(w, r, ScopeRead, "", false)
	if !ok {
		return
	}
	q := r.URL.Query()
	updates, cancel := h.k.Subscribe(SubscribeFilter{TenantID: tenant, WorkflowID: q.Get("workflow_id"), RunID: q.Get("run_id")})
	defer cancel()
	hd := w.Header()
	hd.Set("Content-Type", "text/event-stream")
	hd.Set("Cache-Control", "no-cache")
	hd.Set("Connection", "keep-alive")
	hd.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	send := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	send(map[string]any{"type": "ready", "tenant_id": tenant})
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			fmt.Fprint(w, ": ping\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		case u, ok := <-updates:
			if !ok {
				return
			}
			send(u)
		}
	}
}

func (h *kitAPI) mintToken(w http.ResponseWriter, r *http.Request) {
	if !h.adminOnly(w, r) {
		return
	}
	var req TokenRequest
	if err := decode(w, r, &req); err != nil {
		writeKitErr(w, err)
		return
	}
	res, err := h.k.MintToken(req)
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (h *kitAPI) listRemotes(w http.ResponseWriter, r *http.Request) {
	if !h.adminOnly(w, r) {
		return
	}
	rs, err := h.k.Remotes(r.Context())
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"remotes": rs})
}

func (h *kitAPI) addRemote(w http.ResponseWriter, r *http.Request) {
	if !h.adminOnly(w, r) {
		return
	}
	var body struct {
		URL    string `json:"url"`
		Secret string `json:"secret"`
	}
	if err := decode(w, r, &body); err != nil {
		writeKitErr(w, err)
		return
	}
	ep, err := h.k.AddRemote(r.Context(), body.URL, body.Secret)
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"remote": ep})
}

func (h *kitAPI) syncRemote(w http.ResponseWriter, r *http.Request) {
	if !h.adminOnly(w, r) {
		return
	}
	ep, err := h.k.SyncRemote(r.Context(), r.PathValue("id"))
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"remote": ep})
}

func (h *kitAPI) deleteRemote(w http.ResponseWriter, r *http.Request) {
	if !h.adminOnly(w, r) {
		return
	}
	if err := h.k.RemoveRemote(r.Context(), r.PathValue("id")); err != nil {
		writeKitErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *kitAPI) tenants(w http.ResponseWriter, r *http.Request) {
	if !h.adminOnly(w, r) {
		return
	}
	ts, err := h.k.Tenants(r.Context())
	if err != nil {
		writeKitErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tenants": ts})
}

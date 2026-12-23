package memory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// maxBodyBytes caps request bodies accepted by Handler.
const maxBodyBytes = 4 << 20

// Handler serves m as a REST API. Mount it under a prefix with StripPrefix:
//
//	mux.Handle("/api/memory/", http.StripPrefix("/api/memory", memory.Handler(m)))
//
// Routes (relative to the prefix):
//
//	POST   /memories               add (AddRequest)            -> AddResult
//	GET    /memories?user_id=…     list (ListRequest as query) -> {"results": [Item]}
//	DELETE /memories?user_id=…     delete every memory in the scope
//	GET    /memories/{id}          get one                     -> Item
//	PUT    /memories/{id}          {"text", "metadata"}        -> Item
//	DELETE /memories/{id}          delete one
//	GET    /memories/{id}/history  -> {"results": [Event]}
//	POST   /search                 search (SearchRequest)      -> {"results": [Hit]}
//
// Errors are JSON {"error": "..."} with 400 for invalid requests, 404 for
// unknown IDs and 500 otherwise. Authentication is the caller's job.
func Handler(m Memory) http.Handler {
	h := &handler{m: m}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /memories", h.add)
	mux.HandleFunc("GET /memories", h.list)
	mux.HandleFunc("DELETE /memories", h.deleteAll)
	mux.HandleFunc("GET /memories/{id}", h.get)
	mux.HandleFunc("PUT /memories/{id}", h.update)
	mux.HandleFunc("PATCH /memories/{id}", h.update)
	mux.HandleFunc("DELETE /memories/{id}", h.delete)
	mux.HandleFunc("GET /memories/{id}/history", h.history)
	mux.HandleFunc("POST /search", h.search)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found: "+r.Method+" "+r.URL.Path)
	})
	return mux
}

type handler struct{ m Memory }

func (h *handler) add(w http.ResponseWriter, r *http.Request) {
	var req AddRequest
	if !decodeBody(w, r, &req) {
		return
	}
	res, err := h.m.Add(r.Context(), req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *handler) search(w http.ResponseWriter, r *http.Request) {
	var req SearchRequest
	if !decodeBody(w, r, &req) {
		return
	}
	hits, err := h.m.Search(r.Context(), req)
	if err != nil {
		writeErr(w, err)
		return
	}
	if hits == nil {
		hits = []Hit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": hits})
}

func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := ListRequest{Scope: scopeFromQuery(q), Categories: q["category"]}
	var err error
	if req.Limit, err = intParam(q, "limit"); err != nil {
		writeErr(w, err)
		return
	}
	if req.Offset, err = intParam(q, "offset"); err != nil {
		writeErr(w, err)
		return
	}
	if v := q.Get("as_of"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeErr(w, Invalidf("as_of must be an RFC 3339 time"))
			return
		}
		req.AsOf = &t
	}
	if v := q.Get("include_invalid"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			writeErr(w, Invalidf("include_invalid must be a boolean"))
			return
		}
		req.IncludeInvalid = b
	}
	if v := q.Get("filters"); v != "" {
		if err := json.Unmarshal([]byte(v), &req.Filters); err != nil {
			writeErr(w, Invalidf("filters must be a JSON object"))
			return
		}
	}
	items, err := h.m.List(r.Context(), req)
	if err != nil {
		writeErr(w, err)
		return
	}
	if items == nil {
		items = []Item{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": items})
}

func (h *handler) deleteAll(w http.ResponseWriter, r *http.Request) {
	scope := scopeFromQuery(r.URL.Query())
	if scope.IsZero() {
		writeErr(w, errScopeRequired("delete all"))
		return
	}
	if err := h.m.DeleteAll(r.Context(), scope); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	it, err := h.m.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, it)
}

func (h *handler) update(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text     string         `json:"text"`
		Metadata map[string]any `json:"metadata"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	it, err := h.m.Update(r.Context(), r.PathValue("id"), body.Text, body.Metadata)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, it)
}

func (h *handler) delete(w http.ResponseWriter, r *http.Request) {
	if err := h.m.Delete(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (h *handler) history(w http.ResponseWriter, r *http.Request) {
	evs, err := h.m.History(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if evs == nil {
		evs = []Event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": evs})
}

func scopeFromQuery(q url.Values) Scope {
	return Scope{UserID: q.Get("user_id"), AgentID: q.Get("agent_id"), RunID: q.Get("run_id"), Namespace: q.Get("namespace")}
}

func intParam(q url.Values, name string) (int, error) {
	v := q.Get(name)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, Invalidf("%s must be a non-negative integer", name)
	}
	return n, nil
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		switch {
		case errors.As(err, &tooBig):
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		case errors.Is(err, io.EOF):
			writeError(w, http.StatusBadRequest, "request body is required")
		default:
			writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		}
		return false
	}
	return true
}

// StatusOf maps a Memory error to an HTTP status code.
func StatusOf(err error) int {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrNoLLM):
		return http.StatusBadRequest
	case errors.Is(err, context.Canceled):
		return 499
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout
	}
	var se interface{ StatusCode() int }
	if errors.As(err, &se) && se.StatusCode() >= 400 {
		return se.StatusCode()
	}
	return http.StatusInternalServerError
}

func writeErr(w http.ResponseWriter, err error) {
	msg := err.Error()
	msg = strings.TrimPrefix(msg, "memory: ")
	writeError(w, StatusOf(err), msg)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

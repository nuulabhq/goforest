package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/idempotency"
)

func fingerprint(parts ...any) string {
	// All arguments are JSON request values or normalized blueprint metadata.
	data, err := json.Marshal(parts)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// write runs only after both read and write grants (including nested selections
// and application hooks) have been checked for this particular request. Never
// replay an earlier response as a substitute for authorization.
func (r *request) write(input any, fn func() (record, error)) (record, error) {
	var result record
	run := func() error {
		var err error
		result, err = fn()
		return err
	}
	if r.client == nil || len(r.client.Request().Header.Values("Idempotency-Key")) == 0 {
		err := r.transaction(run)
		return result, err
	}
	req := r.client.Request()
	headers := req.Header.Values("Idempotency-Key")
	raw := strings.TrimSpace(headers[0])
	if len(headers) != 1 || raw == "" || len(raw) > 256 || strings.Contains(raw, ",") {
		return nil, forest.BadRequest("expected one idempotency key of 1–256 bytes")
	}
	if r.principal.ID == "" {
		return nil, forest.Unauthorized("idempotency requires authentication")
	}
	store := r.options.IdempotencyStore
	unavailable := forest.NewHTTPError(503, "idempotency_unavailable", "idempotency store unavailable")
	if store == nil {
		return nil, unavailable
	}
	key := fingerprint("forest.blueprint.v1", r.doc.Name, r.principal.TenantID, r.principal.ID, raw)
	roles := slices.Clone(r.principal.Roles)
	slices.Sort(roles)
	fp := fingerprint(r.schemaID, roles, req.Method, req.URL.RequestURI(), input)
	if key == "" || fp == "" {
		return nil, forest.BadRequest("invalid idempotency input")
	}
	// Hold an unresolved claim for the full retry window. A crash between a
	// database commit and receipt persistence must not immediately allow repeats.
	ttl := r.options.IdempotencyTTL
	rec, owned, err := store.Acquire(r.ctx, key, fp, ttl)
	if err != nil {
		return nil, unavailable
	}
	if !owned {
		if rec == nil {
			return nil, unavailable
		}
		if rec.Fingerprint != fp {
			return nil, forest.NewHTTPError(422, "idempotency_mismatch", "key already used for a different operation")
		}
		if rec.Status == idempotency.StatusInFlight {
			r.client.SetHeader("Retry-After", "1")
			return nil, forest.NewHTTPError(409, "idempotency_in_progress", "idempotent write in progress")
		}
		dec := json.NewDecoder(bytes.NewReader(rec.Body))
		dec.UseNumber()
		if rec.Status != idempotency.StatusCompleted || rec.Encrypted || dec.Decode(&result) != nil {
			return nil, unavailable
		}
		r.client.SetHeader("Idempotent-Replayed", "true")
		return result, nil
	}
	// On a rolled-back statement the claim can be released. An ambiguous
	// Commit failure intentionally leaves it in flight for manual reconciliation.
	attempted := false
	var data []byte
	err = r.transaction(func() error {
		if err := run(); err != nil {
			return err
		}
		b, err := json.Marshal(result)
		if err != nil {
			return err
		}
		data = b
		attempted = true
		return nil
	})
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
	defer cancel()
	if err != nil {
		if !attempted {
			_ = store.Release(ctx, key)
		}
		return nil, err
	}
	receipt := &idempotency.Record{Key: key, Fingerprint: fp, Status: idempotency.StatusCompleted, Body: data, CreatedAt: time.Now().UTC()}
	if err := store.Complete(ctx, receipt, ttl); err != nil {
		// Do not encourage callers to repeat a successful mutation with a new
		// key. A still-pending claim can be reconciled by the application.
		r.client.SetHeader("Idempotency-Receipt", "pending")
	}
	return result, nil
}

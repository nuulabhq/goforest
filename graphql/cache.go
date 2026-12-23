package graphql

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/cache"
)

// CacheScope specifies whether a cached GraphQL response may be shared across users (public)
// or is specific to an authenticated caller (private).
type CacheScope string

const (
	CachePublic  CacheScope = "PUBLIC"
	CachePrivate CacheScope = "PRIVATE"
)

// PersistedQueryConfig configures Automatic Persisted Queries (APQ) and
// strict Trusted Documents (allow-listed query hashes for production security & CDN caching).
type PersistedQueryConfig struct {
	// Enabled turns on Apollo-standard Automatic Persisted Queries (APQ).
	Enabled bool
	// TrustedOnly rejects any ad-hoc query whose SHA-256 hash is not pre-registered
	// in TrustedDocuments (eliminates arbitrary client queries in production).
	TrustedOnly bool
	// TrustedDocuments maps SHA-256 hex hash -> GraphQL query document string.
	TrustedDocuments map[string]string
}

type persistedQueryStore struct {
	mu          sync.RWMutex
	enabled     bool
	trustedOnly bool
	queries     map[string]string
}

func newPersistedQueryStore(cfg PersistedQueryConfig) *persistedQueryStore {
	s := &persistedQueryStore{
		enabled:     cfg.Enabled || cfg.TrustedOnly || len(cfg.TrustedDocuments) > 0,
		trustedOnly: cfg.TrustedOnly,
		queries:     make(map[string]string, len(cfg.TrustedDocuments)),
	}
	for hash, q := range cfg.TrustedDocuments {
		s.queries[strings.ToLower(strings.TrimSpace(hash))] = q
	}
	return s
}

// HashQuery returns the standard SHA-256 hex digest used by APQ and Trusted Documents.
func HashQuery(query string) string {
	sum := sha256.Sum256([]byte(query))
	return hex.EncodeToString(sum[:])
}

// resolve resolves APQ / Trusted Document extensions on an incoming Request.
func (p *persistedQueryStore) resolve(req *Request) *Error {
	if p == nil || !p.enabled {
		return nil
	}

	hash := extractPersistedHash(req.Extensions)

	// Strict Trusted Documents mode: require hash to exist in allow-list
	if p.trustedOnly {
		if hash == "" && req.Query != "" {
			hash = HashQuery(req.Query)
		}
		p.mu.RLock()
		allowedQuery, ok := p.queries[hash]
		p.mu.RUnlock()
		if !ok {
			return &Error{
				Message: "graphql: query is not in the Trusted Documents allow-list",
				Extensions: map[string]any{
					"code":   "PERSISTED_QUERY_NOT_ALLOWED",
					"status": http.StatusForbidden,
				},
			}
		}
		req.Query = allowedQuery
		return nil
	}

	// Standard Apollo APQ protocol
	if hash == "" {
		return nil
	}

	if req.Query == "" {
		p.mu.RLock()
		q, ok := p.queries[hash]
		p.mu.RUnlock()
		if !ok {
			return &Error{
				Message: "PersistedQueryNotFound",
				Extensions: map[string]any{
					"code":   "PERSISTED_QUERY_NOT_FOUND",
					"status": http.StatusOK, // APQ clients expect 200 with PERSISTED_QUERY_NOT_FOUND to trigger retry
				},
			}
		}
		req.Query = q
		return nil
	}

	// Verify hash matches supplied query and persist it
	actual := HashQuery(req.Query)
	if !strings.EqualFold(actual, hash) {
		return &Error{
			Message: "provided sha256Hash does not match query",
			Extensions: map[string]any{
				"code":   "PERSISTED_QUERY_HASH_MISMATCH",
				"status": http.StatusBadRequest,
			},
		}
	}
	p.mu.Lock()
	p.queries[actual] = req.Query
	p.mu.Unlock()
	return nil
}

func extractPersistedHash(ext map[string]any) string {
	if ext == nil {
		return ""
	}
	pq, ok := ext["persistedQuery"].(map[string]any)
	if !ok {
		return ""
	}
	hash, _ := pq["sha256Hash"].(string)
	return strings.ToLower(strings.TrimSpace(hash))
}

func computeResponseCacheKey(req Request, scope CacheScope, subject string) string {
	h := sha256.New()
	h.Write([]byte(req.Query))
	h.Write([]byte{0})
	h.Write([]byte(req.OperationName))
	h.Write([]byte{0})
	if len(req.Variables) > 0 {
		b, _ := json.Marshal(req.Variables)
		h.Write(b)
	}
	if scope == CachePrivate && subject != "" {
		h.Write([]byte{0})
		h.Write([]byte(subject))
	}
	return "gql:resp:" + hex.EncodeToString(h.Sum(nil))
}

func computeETag(payload []byte) string {
	sum := sha256.Sum256(payload)
	return `W/"` + hex.EncodeToString(sum[:12]) + `"`
}

func readCachedResponse(ctx context.Context, store cache.Store, key string) ([]byte, bool) {
	if store == nil {
		return nil, false
	}
	raw, ok, err := store.Get(ctx, key)
	if err != nil || !ok {
		return nil, false
	}
	return raw, true
}

func formatCacheControlHeader(maxAge time.Duration, scope CacheScope) string {
	secs := int(maxAge.Seconds())
	if secs <= 0 {
		return "no-store"
	}
	if scope == CachePrivate {
		return fmt.Sprintf("private, max-age=%d", secs)
	}
	return fmt.Sprintf("public, max-age=%d", secs)
}

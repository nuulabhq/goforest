// Package session provides reusable, store-backed browser session state for
// Forest applications (such as multi-step forms, drafts, and flash messages).
//
// Browser cookies hold only an opaque 256-bit random session identifier; state
// lives in an existing Forest cache.Store or CAS session store (memory, Redis,
// or SQL) indexed by a SHA-256 digest of the identifier, with optional
// AES-256-GCM encryption at rest.
//
// Keep authentication credentials, refresh token rotation, and account
// revocation in auth.SessionManager, auth.RefreshTokenManager, or
// blueprint/services account sessions, and call Session.Rotate across
// privilege or workflow boundaries.
package session

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

const (
	defaultCookieName  = "forest_sid"
	defaultIdleTTL     = 30 * time.Minute
	defaultAbsoluteTTL = 24 * time.Hour
	defaultMaxBytes    = 64 << 10 // 64 KiB
	sessionIDRawBytes  = 32       // 256 bits of entropy
)

var (
	// ErrPayloadTooLarge is returned when serialized session state exceeds Config.MaxBytes.
	ErrPayloadTooLarge = errors.New("session: payload exceeds maximum configured size")

	// ErrConflict means another request changed, rotated, expired or revoked the session.
	ErrConflict = errors.New("session: record changed or expired")

	// ErrResponseStarted means Save was called after the response was committed.
	ErrResponseStarted = errors.New("session: response already started")

	managerKeySeq atomic.Uint64
)

// Config configures a browser session Manager.
// Cookie defaults are secure by default: HttpOnly is always true, Secure is true
// unless AllowInsecureHTTP is explicitly enabled, and SameSite defaults to Lax.
type Config struct {
	// Store persists opaque session records (defaults to a local bounded memory store).
	// Multiple processes require FromCASStore with a shared SQLSessionStore or RedisSessionStore.
	Store Store
	// CookieName sets the browser session cookie name (default "forest_sid").
	CookieName string
	// Secret optionally enables AES-256-GCM encryption of session records stored in Store.
	// When non-empty it must be at least 16 bytes.
	Secret string
	// IdleTTL is the inactivity lifetime of a session (default 30m).
	IdleTTL time.Duration
	// AbsoluteTTL caps total session lifetime from creation, even with Sliding enabled
	// (default 24h; set to a negative duration to disable the absolute cap).
	AbsoluteTTL time.Duration
	// Sliding extends IdleTTL (bounded by AbsoluteTTL) on active read requests when true.
	Sliding bool
	// Path sets the cookie Path attribute (default "/").
	Path string
	// Domain sets the optional cookie Domain attribute.
	Domain string
	// SameSite sets the cookie SameSite attribute (default http.SameSiteLaxMode).
	SameSite http.SameSite
	// AllowInsecureHTTP clears the Secure cookie flag for local plaintext HTTP development.
	// Leave false (default) in production so session cookies are sent only over HTTPS.
	AllowInsecureHTTP bool
	// Partitioned sets the Cookie Partitioned (CHIPS) attribute when true.
	Partitioned bool
	// MaxBytes bounds the serialized session payload size in bytes (default 64 KiB).
	MaxBytes int
	// Now optionally overrides the clock (default time.Now), useful for deterministic tests.
	Now func() time.Time
}

// Manager manages typed browser sessions backed by a Store.
type Manager[T any] struct {
	cfg      Config
	cipher   *auth.Cipher
	ctxKey   string
	typeKey  string
	secure   bool
	now      func() time.Time
	hasAbs   bool
	absLimit time.Duration
}

// New constructs a typed browser session Manager[T].
func New[T any](cfg Config) (*Manager[T], error) {
	if cfg.Store == nil {
		cfg.Store = NewMemoryStore()
	}
	if cfg.CookieName == "" {
		cfg.CookieName = defaultCookieName
	}
	if !isValidCookieName(cfg.CookieName) {
		return nil, fmt.Errorf("session: invalid cookie name %q", cfg.CookieName)
	}
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = defaultIdleTTL
	}
	hasAbs := true
	absLimit := cfg.AbsoluteTTL
	switch {
	case absLimit == 0:
		absLimit = defaultAbsoluteTTL
	case absLimit < 0:
		hasAbs = false
		absLimit = 0
	}
	if cfg.Path == "" {
		cfg.Path = "/"
	}
	if cfg.SameSite == 0 {
		cfg.SameSite = http.SameSiteLaxMode
	}
	secure := !cfg.AllowInsecureHTTP
	if cfg.SameSite == http.SameSiteNoneMode && !secure {
		return nil, errors.New("session: SameSite=None requires Secure cookies (AllowInsecureHTTP must be false)")
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = defaultMaxBytes
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	var cipher *auth.Cipher
	if cfg.Secret != "" {
		var err error
		cipher, err = auth.NewCipherFromSecret(cfg.Secret)
		if err != nil {
			return nil, fmt.Errorf("session: %w", err)
		}
	}

	seq := managerKeySeq.Add(1)
	return &Manager[T]{
		cfg:      cfg,
		cipher:   cipher,
		ctxKey:   fmt.Sprintf("__forest_session_mgr_%d", seq),
		typeKey:  typeCtxKey[T](),
		secure:   secure,
		now:      nowFn,
		hasAbs:   hasAbs,
		absLimit: absLimit,
	}, nil
}

// NewMap constructs a session Manager storing dynamic map[string]any state.
func NewMap(cfg Config) (*Manager[map[string]any], error) {
	return New[map[string]any](cfg)
}

func typeCtxKey[T any]() string {
	rt := reflect.TypeFor[T]()
	if rt == nil {
		return "__forest_session_type_any"
	}
	return "__forest_session_type_" + rt.PkgPath() + "." + rt.String()
}

type storedRecord[T any] struct {
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	ExpiresAt time.Time `json:"expires_at"`
	MaxExpiry time.Time `json:"max_expiry,omitempty"`
	Data      T         `json:"data"`
}

// Session represents one request's handle to typed browser session state.
// Modifications are persisted automatically before response headers are written,
// or earlier when Save is called explicitly.
type Session[T any] struct {
	mgr *Manager[T]
	ctx *forest.Ctx

	mu          sync.Mutex
	id          string
	snapshot    []byte
	data        T
	createdAt   time.Time
	expiresAt   time.Time
	maxExpiry   time.Time
	loaded      bool
	active      bool
	dirty       bool
	rotate      bool
	revoked     bool
	staleCookie bool
	renew       bool
	started     bool
	reset       bool
}

// FromCtx retrieves the request's *Session[T] attached by a Manager[T].Middleware().
// When using multiple managers of the same type T, prefer mgr.FromCtx(ctx).
func FromCtx[T any](ctx *forest.Ctx) (*Session[T], bool) {
	if ctx == nil {
		return nil, false
	}
	return forest.GetAs[*Session[T]](ctx, typeCtxKey[T]())
}

// FromCtx retrieves the *Session[T] attached by this specific Manager instance.
func (m *Manager[T]) FromCtx(ctx *forest.Ctx) (*Session[T], bool) {
	if ctx == nil {
		return nil, false
	}
	return forest.GetAs[*Session[T]](ctx, m.ctxKey)
}

// Middleware loads any existing browser session from Store, attaches *Session[T]
// to ctx, and commits changes (creation, sliding renewal, rotation, or revocation)
// before HTTP response headers are flushed.
func (m *Manager[T]) Middleware() forest.Middleware {
	return func(next forest.HandlerFunc) forest.HandlerFunc {
		return func(ctx *forest.Ctx) error {
			sess := &Session[T]{mgr: m, ctx: ctx}

			addSessionVary(ctx.Response().Header())
			if ck, err := ctx.Cookie(m.cfg.CookieName); err == nil && ck.Value != "" {
				rec, raw, loadErr := m.load(ctx.Context(), ck.Value)
				if loadErr != nil {
					return sessionHTTPError(loadErr)
				}
				if raw != nil {
					sess.id = ck.Value
					sess.snapshot = raw
					sess.renew = m.cfg.Sliding
					sess.data = rec.Data
					sess.createdAt = rec.CreatedAt
					sess.expiresAt = rec.ExpiresAt
					sess.maxExpiry = rec.MaxExpiry
					sess.loaded = true
					sess.active = true
				} else {
					// Stale, expired, or unknown cookie: clear it unless replaced.
					sess.staleCookie = true
				}
			}

			ctx.Set(m.ctxKey, sess)
			ctx.Set(m.typeKey, sess)

			var writer *sessionCommitWriter[T]
			ctx.WrapResponseWriter(func(w http.ResponseWriter) http.ResponseWriter {
				writer = &sessionCommitWriter[T]{
					ResponseWriter: w,
					sess:           sess,
				}
				return writer
			})

			// Error filters can write through this wrapper after next returns.
			// They must never persist changes from a failed or panicking handler.
			defer func() { writer.finished = true }()
			err := next(ctx)
			if writer.failed != nil {
				return writer.failed
			}
			if writer.started {
				return err
			}
			if err != nil {
				if sess.pendingRevocation() {
					sess.Revoke()
					if e := sess.Save(); e != nil {
						return sessionHTTPError(e)
					}
				}
				return err
			}
			if e := sess.Save(); e != nil {
				return sessionHTTPError(e)
			}
			return nil
		}
	}
}

func sessionHTTPError(err error) *forest.HTTPError {
	if errors.Is(err, ErrConflict) {
		return forest.Conflict("session changed or expired").WithCause(err)
	}
	if errors.Is(err, ErrPayloadTooLarge) {
		return forest.NewHTTPError(http.StatusRequestEntityTooLarge, "session_too_large", err.Error()).WithCause(err)
	}
	return forest.ServiceUnavailable("session storage unavailable").WithCause(err)
}

// RevokeID removes a session record directly from the backing Store by its cookie ID.
func (m *Manager[T]) RevokeID(ctx context.Context, sessionID string) error {
	if !isValidSessionID(sessionID) {
		return nil
	}
	return revokeRecord(ctx, m.cfg.Store, m.storeKey(sessionID))
}

// ID returns the current opaque session identifier (empty until persisted).
func (s *Session[T]) ID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.id
}

// IsNew reports whether this session has yet to be loaded or saved.
func (s *Session[T]) IsNew() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.loaded
}

// Data returns the current session value (or the zero value of T if inactive).
func (s *Session[T]) Data() T {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data
}

// Get returns the current session value and reports whether session state is active.
func (s *Session[T]) Get() (T, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data, s.active
}

// Set replaces the session state and marks it to be persisted.
func (s *Session[T]) Set(val T) {
	s.mu.Lock()
	s.data = val
	s.markDirty()
	s.mu.Unlock()
}

// Update mutates the session state in place and marks it to be persisted.
func (s *Session[T]) Update(fn func(*T)) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.data)
	s.markDirty()
}

func (s *Session[T]) markDirty() {
	if s.revoked {
		s.reset = true
		s.rotate = true
		s.createdAt = time.Time{}
		s.maxExpiry = time.Time{}
		s.expiresAt = time.Time{}
	}
	s.active = true
	s.dirty = true
	s.revoked = false
	s.staleCookie = false
}

// Rotate schedules session ID rotation on commit: a fresh 256-bit ID is issued,
// the previous store entry is deleted, and a new Set-Cookie is written.
func (s *Session[T]) Rotate() {
	s.mu.Lock()
	if s.active || s.loaded {
		s.rotate = true
	}
	s.mu.Unlock()
}

// Revoke destroys the session state, deletes the backing store entry on commit,
// and expires the browser cookie.
func (s *Session[T]) Revoke() {
	var zero T
	s.mu.Lock()
	s.data = zero
	s.active = false
	s.dirty = false
	s.rotate = false
	s.revoked = true
	s.mu.Unlock()
}

// CreatedAt returns when the session was originally created (zero if not yet saved).
func (s *Session[T]) CreatedAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.createdAt
}

// ExpiresAt returns the current inactivity expiration timestamp (zero if not yet saved).
func (s *Session[T]) ExpiresAt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.expiresAt
}

// MaxExpiry returns the hard absolute expiration ceiling (zero if disabled or unsaved).
func (s *Session[T]) MaxExpiry() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxExpiry
}

// Save explicitly persists pending changes, rotation, or revocation to the Store
// and writes Set-Cookie headers immediately. Call Save before writing a response
// if the handler needs to inspect and handle store errors directly.
func (s *Session[T]) Save() error {
	return s.commitTo(s.ctx.Response(), false)
}

func (s *Session[T]) pendingRevocation() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revoked || s.reset
}

func (s *Session[T]) commitTo(w http.ResponseWriter, starting bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return ErrResponseStarted
	}
	s.started = starting
	ctx := s.ctx.Context()
	now := s.mgr.now().UTC()
	if s.revoked || (s.staleCookie && !s.active) {
		if s.id != "" {
			if err := s.mgr.RevokeID(ctx, s.id); err != nil {
				return err
			}
		}
		var zero T
		s.id, s.snapshot, s.data = "", nil, zero
		s.createdAt, s.expiresAt, s.maxExpiry = time.Time{}, time.Time{}, time.Time{}
		s.loaded, s.active, s.staleCookie = false, false, false
		s.revoked, s.reset, s.renew = false, false, false
		s.writeCookie(w, s.mgr.expiredCookie())
		return nil
	}
	if !s.dirty && !s.rotate && !s.renew {
		return nil
	}

	newID := s.id
	if newID == "" || s.rotate {
		gen, err := generateSessionID()
		if err != nil {
			return err
		}
		newID = gen
	}
	createdAt := s.createdAt
	if createdAt.IsZero() {
		createdAt = now
	}
	maxExpiry := s.maxExpiry
	if s.mgr.hasAbs && maxExpiry.IsZero() {
		maxExpiry = createdAt.Add(s.mgr.absLimit)
	}
	expiresAt := now.Add(s.mgr.cfg.IdleTTL)
	if !maxExpiry.IsZero() && expiresAt.After(maxExpiry) {
		expiresAt = maxExpiry
	}
	ttl := expiresAt.Sub(now)
	if ttl <= 0 || (!s.expiresAt.IsZero() && !now.Before(s.expiresAt)) {
		return ErrConflict
	}

	rec := storedRecord[T]{CreatedAt: createdAt, UpdatedAt: now, ExpiresAt: expiresAt, MaxExpiry: maxExpiry, Data: s.data}
	encoded, err := s.mgr.encodeRecord(newID, rec)
	if err != nil {
		return err
	}
	// Invalidate the old ID before issuing its replacement. If inserting the
	// fresh record fails, retry only the insert. Never restore the old ID.
	if s.id != "" && s.id != newID {
		if err := swapRecord(ctx, s.mgr.cfg.Store, s.mgr.storeKey(s.id), s.snapshot, nil, 0); err != nil {
			return err
		}
		s.id, s.snapshot = "", nil
	}
	if err := swapRecord(ctx, s.mgr.cfg.Store, s.mgr.storeKey(newID), s.snapshot, encoded, ttl); err != nil {
		return err
	}
	s.id, s.snapshot = newID, encoded
	s.createdAt, s.expiresAt, s.maxExpiry = createdAt, expiresAt, maxExpiry
	s.loaded = true
	s.dirty, s.rotate, s.reset = false, false, false
	s.staleCookie, s.renew = false, false
	s.writeCookie(w, s.mgr.sessionCookie(newID, expiresAt, ttl))
	return nil
}

// A second explicit Save replaces our own outgoing cookie. Leave other
// middleware's cookies alone.
func (s *Session[T]) writeCookie(w http.ResponseWriter, ck *http.Cookie) {
	h := w.Header()
	addSessionVary(h)
	existing := h.Values("Set-Cookie")
	for i, v := range existing {
		if strings.HasPrefix(v, ck.Name+"=") {
			existing[i] = ck.String()
			return
		}
	}
	http.SetCookie(w, ck)
}

func (m *Manager[T]) load(ctx context.Context, sessionID string) (storedRecord[T], []byte, error) {
	var zero storedRecord[T]
	if !isValidSessionID(sessionID) {
		return zero, nil, nil
	}
	raw, ok, err := m.cfg.Store.Get(ctx, m.storeKey(sessionID))
	if err != nil || !ok {
		return zero, nil, err
	}
	rec, err := m.decodeRecord(sessionID, raw)
	if err != nil {
		return zero, nil, err
	}
	now := m.now().UTC()
	if (!rec.ExpiresAt.IsZero() && !now.Before(rec.ExpiresAt)) || (!rec.MaxExpiry.IsZero() && !now.Before(rec.MaxExpiry)) {
		// Let the backing TTL expire the record. A concurrent renewal may have
		// already written a newer value under the same key.
		return zero, nil, nil
	}
	return rec, raw, nil
}

func (m *Manager[T]) encodeRecord(sessionID string, rec storedRecord[T]) ([]byte, error) {
	plain, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	if len(plain) > m.cfg.MaxBytes {
		return nil, ErrPayloadTooLarge
	}
	if m.cipher == nil {
		return plain, nil
	}
	return m.cipher.Encrypt(plain, m.recordAAD(sessionID))
}

func (m *Manager[T]) decodeRecord(sessionID string, raw []byte) (storedRecord[T], error) {
	var rec storedRecord[T]
	plain := raw
	if m.cipher != nil {
		var err error
		plain, err = m.cipher.Decrypt(raw, m.recordAAD(sessionID))
		if err != nil {
			return rec, err
		}
	}
	if err := json.Unmarshal(plain, &rec); err != nil {
		return rec, err
	}
	return rec, nil
}

func (m *Manager[T]) storeKey(sessionID string) string {
	sum := sha256.Sum256([]byte("forest:session:v1:" + m.cfg.CookieName + "\x00" + sessionID))
	return "sid:" + hex.EncodeToString(sum[:])
}

func (m *Manager[T]) recordAAD(sessionID string) []byte {
	return []byte(m.cfg.CookieName + ":" + m.storeKey(sessionID))
}

func (m *Manager[T]) sessionCookie(id string, expiresAt time.Time, ttl time.Duration) *http.Cookie {
	maxAge := int(ttl.Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	return &http.Cookie{
		Name:        m.cfg.CookieName,
		Value:       id,
		Path:        m.cfg.Path,
		Domain:      m.cfg.Domain,
		Expires:     expiresAt.UTC(),
		MaxAge:      maxAge,
		HttpOnly:    true,
		Secure:      m.secure,
		SameSite:    m.cfg.SameSite,
		Partitioned: m.cfg.Partitioned,
	}
}

func (m *Manager[T]) expiredCookie() *http.Cookie {
	return &http.Cookie{
		Name:        m.cfg.CookieName,
		Value:       "",
		Path:        m.cfg.Path,
		Domain:      m.cfg.Domain,
		Expires:     time.Unix(0, 0).UTC(),
		MaxAge:      -1,
		HttpOnly:    true,
		Secure:      m.secure,
		SameSite:    m.cfg.SameSite,
		Partitioned: m.cfg.Partitioned,
	}
}

type sessionCommitWriter[T any] struct {
	http.ResponseWriter
	sess     *Session[T]
	started  bool
	finished bool
	failed   error
}

func (w *sessionCommitWriter[T]) ForestResponseStatus() int {
	if he, ok := w.failed.(*forest.HTTPError); ok {
		return he.Status
	}
	return 0
}

func (w *sessionCommitWriter[T]) WriteHeader(code int) {
	if w.started {
		return
	}
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.started = true
	if !w.finished {
		if err := w.sess.commitTo(w.ResponseWriter, true); err != nil {
			he := sessionHTTPError(err)
			w.failed = he
			h := w.Header()
			for _, name := range []string{"Content-Type", "Content-Encoding", "Content-Length", "Content-Disposition", "Location", "ETag", "Content-Range"} {
				h.Del(name)
			}
			h.Set("Cache-Control", "no-store")
			h.Set("Content-Type", "application/json; charset=utf-8")
			w.ResponseWriter.WriteHeader(he.Status)
			_ = json.NewEncoder(w.ResponseWriter).Encode(he)
			return
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *sessionCommitWriter[T]) Write(p []byte) (int, error) {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	if w.failed != nil {
		return 0, w.failed
	}
	return w.ResponseWriter.Write(p)
}

func (w *sessionCommitWriter[T]) Flush() {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (w *sessionCommitWriter[T]) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func generateSessionID() (string, error) {
	var raw [sessionIDRawBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func isValidSessionID(id string) bool {
	if len(id) < 32 || len(id) > 128 {
		return false
	}
	for i := range len(id) {
		ch := id[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			continue
		}
		return false
	}
	return true
}

func isValidCookieName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		ch := name[i]
		if ch <= 0x20 || ch >= 0x7f || strings.ContainsRune(`()<>@,;:\"/[]?={}`, rune(ch)) {
			return false
		}
	}
	return true
}

func addSessionVary(h http.Header) {
	for _, existing := range h.Values("Vary") {
		for _, part := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "Cookie") {
				return
			}
		}
	}
	h.Add("Vary", "Cookie")
}

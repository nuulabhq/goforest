package services

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"sync"
	"time"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

// SessionStore must provide strongly consistent single-key operations. Get
// returns nil for an absent or expired key. CompareAndSwap treats nil old as
// insert-only and nil next as a conditional delete. TTL applies to new values.
// Implementations must never expose caller-owned byte slices to later writes.
type SessionStore interface {
	Ping(context.Context) error
	Get(ctx context.Context, key string) ([]byte, error)
	CompareAndSwap(ctx context.Context, key string, old, next []byte, ttl time.Duration) (bool, error)
}

// Keep the input limits identical across shared session backends.
const maxSessionValue = 8 << 20

var sessionNamespace = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)

func validateSessionNamespace(name string) error {
	if !sessionNamespace.MatchString(name) {
		return errors.New("session namespace must contain 1 to 128 letters, digits or ._:-")
	}
	return nil
}

func validateSessionKey(key string) error {
	if len(key) == 0 || len(key) > 128 {
		return errors.New("session key must contain 1 to 128 bytes")
	}
	for i := range len(key) {
		if key[i] < 0x20 || key[i] > 0x7e {
			return errors.New("session key must use printable ASCII")
		}
	}
	return nil
}

func validateSessionSwap(key string, old, next []byte, ttl time.Duration) error {
	if err := validateSessionKey(key); err != nil {
		return err
	}
	if old == nil && next == nil {
		return errors.New("session change requires an old or a new value")
	}
	for _, value := range [][]byte{old, next} {
		if value != nil && (len(value) == 0 || len(value) > maxSessionValue) {
			return errors.New("session value must contain 1 byte to 8 MiB")
		}
	}
	if next != nil && ttl <= 0 {
		return errors.New("session write requires a positive lifetime")
	}
	return nil
}

func pingSessionStore(ctx context.Context, s SessionStore) error {
	key := "probe:" + rand.Text()
	var old []byte
	for _, next := range [][]byte{[]byte("check"), []byte("updated"), nil} {
		ok, err := s.CompareAndSwap(ctx, key, old, next, 5*time.Second)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("session readiness check failed to update the probe")
		}
		got, err := s.Get(ctx, key)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, next) {
			return errors.New("session readiness check returned stale data")
		}
		old = next
	}
	return nil
}

type sessionItem struct {
	value []byte
	until time.Time
}
type memorySessions struct {
	mu        sync.Mutex
	nextSweep time.Time
	records   map[string]sessionItem
}

// NewMemorySessionStore is bounded and isolated to one process. Use a shared
// Redis or SQL store for deployments that run more than one process.
func NewMemorySessionStore() SessionStore                { return &memorySessions{records: map[string]sessionItem{}} }
func (m *memorySessions) Ping(ctx context.Context) error { return ctx.Err() }
func (m *memorySessions) get(key string, now time.Time) []byte {
	rec, ok := m.records[key]
	if ok && !now.Before(rec.until) {
		delete(m.records, key)
		return nil
	}
	return rec.value
}
func (m *memorySessions) Get(ctx context.Context, key string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateSessionKey(key); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return bytes.Clone(m.get(key, time.Now())), nil
}
func (m *memorySessions) CompareAndSwap(ctx context.Context, key string, old, next []byte, ttl time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := validateSessionSwap(key, old, next, ttl); err != nil {
		return false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if !bytes.Equal(m.get(key, now), old) {
		return false, nil
	}
	if next == nil {
		delete(m.records, key)
		return true, nil
	}
	if now.After(m.nextSweep) {
		for k, v := range m.records {
			if !now.Before(v.until) {
				delete(m.records, k)
			}
		}
		m.nextSweep = now.Add(time.Minute)
	}
	if old == nil && len(m.records) >= 65536 {
		return false, errors.New("local session store full")
	}
	m.records[key] = sessionItem{bytes.Clone(next), now.Add(ttl)}
	return true, nil
}

func fingerprint(value string) string { v := hash(value); return hex.EncodeToString(v[:]) }
func unavailable() error              { return forest.ServiceUnavailable("session service unavailable") }

// PutChallenge protects one-use state with the random challenge token itself.
// Only a domain-separated lookup digest and authenticated ciphertext are stored.
// The token must be a fresh high-entropy value, never a PIN or a password.
func PutChallenge(ctx context.Context, store SessionStore, purpose, key string, data []byte, ttl time.Duration) error {
	if len(key) < 32 || len(key) > 128 {
		return errors.New("invalid challenge token")
	}
	cipher, err := auth.NewCipherFromSecret(key)
	if err != nil {
		return err
	}
	value, err := cipher.Encrypt(data, []byte(purpose))
	if err != nil {
		return err
	}
	ok, err := store.CompareAndSwap(ctx, "once:"+fingerprint(purpose+"\x00"+key), nil, value, ttl)
	if err != nil || !ok {
		return unavailable()
	}
	return nil
}

// TakeChallenge consumes a challenge exactly once across all workers.
// Missing, expired and already consumed challenges return nil, nil.
func TakeChallenge(ctx context.Context, store SessionStore, purpose, key string) ([]byte, error) {
	if len(key) < 32 || len(key) > 128 {
		return nil, nil
	}
	k := "once:" + fingerprint(purpose+"\x00"+key)
	encrypted, err := store.Get(ctx, k)
	if err != nil {
		return nil, unavailable()
	}
	if encrypted == nil {
		return nil, nil
	}
	ok, err := store.CompareAndSwap(ctx, k, encrypted, nil, 0)
	if err != nil {
		return nil, unavailable()
	}
	if !ok {
		return nil, nil
	}
	cipher, err := auth.NewCipherFromSecret(key)
	if err != nil {
		return nil, unavailable()
	}
	data, err := cipher.Decrypt(encrypted, []byte(purpose))
	if err != nil {
		return nil, unavailable()
	}
	return data, nil
}

type challenge struct {
	Mailbox    string
	Secret     []byte
	User       User
	Generation string
}

func (s *Server) reserve(ctx context.Context, purpose, key string, ch challenge) error {
	data, err := json.Marshal(ch)
	if err != nil {
		return unavailable()
	}
	return PutChallenge(ctx, s.opts.Sessions, "login:"+purpose, key, data, 5*time.Minute)
}
func (s *Server) consume(ctx context.Context, key, purpose string) (challenge, bool, error) {
	data, err := TakeChallenge(ctx, s.opts.Sessions, "login:"+purpose, key)
	if err != nil || data == nil {
		return challenge{}, false, err
	}
	var ch challenge
	if json.Unmarshal(data, &ch) != nil {
		return challenge{}, false, unavailable()
	}
	return ch, true, nil
}

// All replicas share these token buckets. Each accepted request adds one
// interval of debt. Expiring the record once its debt is paid is safe.
func (s *Server) allowAuth(ctx context.Context, key string, burst int, interval time.Duration) (bool, error) {
	window := time.Duration(burst) * interval
	for range 32 {
		raw, err := s.opts.Sessions.Get(ctx, key)
		if err != nil {
			return false, unavailable()
		}
		var next int64
		if raw != nil && json.Unmarshal(raw, &next) != nil {
			return false, unavailable()
		}
		now := time.Now().UnixNano()
		next = max(next, now) + int64(interval)
		if next > now+int64(window) {
			return false, nil
		}
		value, _ := json.Marshal(next)
		ok, err := s.opts.Sessions.CompareAndSwap(ctx, key, raw, value, window+interval)
		if err != nil {
			return false, unavailable()
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

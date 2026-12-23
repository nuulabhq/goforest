package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

var (
	// ErrRefreshTokenInvalid is returned when a refresh token is unknown, expired, or revoked.
	ErrRefreshTokenInvalid = errors.New("auth: invalid or expired refresh token")
	// ErrRefreshTokenReused is returned when a previously rotated refresh token is replayed
	// (indicating theft); the entire token family is immediately revoked.
	ErrRefreshTokenReused = errors.New("auth: refresh token reuse detected; family revoked")
)

// RefreshTokenRecord stores metadata for a hashed opaque refresh token.
type RefreshTokenRecord struct {
	TokenHash string         `json:"token_hash"`
	FamilyID  string         `json:"family_id"`
	Subject   string         `json:"subject"`
	Meta      map[string]any `json:"meta,omitempty"`
	IssuedAt  time.Time      `json:"issued_at"`
	ExpiresAt time.Time      `json:"expires_at"`
	Used      bool           `json:"used"`
	Revoked   bool           `json:"revoked"`
}

// RefreshTokenStore persists hashed refresh tokens for rotation and revocation.
type RefreshTokenStore interface {
	Save(ctx context.Context, rec *RefreshTokenRecord) error
	FindByHash(ctx context.Context, tokenHash string) (*RefreshTokenRecord, error)
	MarkUsed(ctx context.Context, tokenHash string) error
	RevokeFamily(ctx context.Context, familyID string) error
	RevokeSubject(ctx context.Context, subject string) error
}

// MemoryRefreshTokenStore is a concurrency-safe in-memory RefreshTokenStore.
type MemoryRefreshTokenStore struct {
	mu      sync.RWMutex
	byHash  map[string]*RefreshTokenRecord
}

// NewMemoryRefreshTokenStore creates an in-memory RefreshTokenStore.
func NewMemoryRefreshTokenStore() *MemoryRefreshTokenStore {
	return &MemoryRefreshTokenStore{byHash: make(map[string]*RefreshTokenRecord)}
}

func (s *MemoryRefreshTokenStore) Save(_ context.Context, rec *RefreshTokenRecord) error {
	s.mu.Lock()
	cp := *rec
	s.byHash[rec.TokenHash] = &cp
	s.mu.Unlock()
	return nil
}

func (s *MemoryRefreshTokenStore) FindByHash(_ context.Context, tokenHash string) (*RefreshTokenRecord, error) {
	s.mu.RLock()
	rec, ok := s.byHash[tokenHash]
	s.mu.RUnlock()
	if !ok {
		return nil, ErrRefreshTokenInvalid
	}
	cp := *rec
	return &cp, nil
}

func (s *MemoryRefreshTokenStore) MarkUsed(_ context.Context, tokenHash string) error {
	s.mu.Lock()
	if rec, ok := s.byHash[tokenHash]; ok {
		rec.Used = true
	}
	s.mu.Unlock()
	return nil
}

func (s *MemoryRefreshTokenStore) RevokeFamily(_ context.Context, familyID string) error {
	s.mu.Lock()
	for _, rec := range s.byHash {
		if rec.FamilyID == familyID {
			rec.Revoked = true
		}
	}
	s.mu.Unlock()
	return nil
}

func (s *MemoryRefreshTokenStore) RevokeSubject(_ context.Context, subject string) error {
	s.mu.Lock()
	for _, rec := range s.byHash {
		if rec.Subject == subject {
			rec.Revoked = true
		}
	}
	s.mu.Unlock()
	return nil
}

// RefreshTokenManager issues, rotates, and revokes opaque refresh tokens with
// automatic reuse-detection family revocation (RFC 9700 / OAuth2 best practice).
type RefreshTokenManager struct {
	store RefreshTokenStore
	ttl   time.Duration
}

// NewRefreshTokenManager creates a RefreshTokenManager (defaults to in-memory store and 30-day TTL).
func NewRefreshTokenManager(store RefreshTokenStore, ttl time.Duration) *RefreshTokenManager {
	if store == nil {
		store = NewMemoryRefreshTokenStore()
	}
	if ttl <= 0 {
		ttl = 30 * 24 * time.Hour
	}
	return &RefreshTokenManager{store: store, ttl: ttl}
}

// Issue creates a brand new refresh token family for subject and returns the plaintext token
// (to send to the client once) along with the stored hashed record.
func (m *RefreshTokenManager) Issue(ctx context.Context, subject string, meta map[string]any) (string, *RefreshTokenRecord, error) {
	return m.issueInFamily(ctx, subject, newRefreshFamilyID(), meta)
}

// Rotate validates plainToken, detects replay of already-rotated tokens (revoking the entire
// family on reuse), marks the old token used, and issues a fresh rotated token in the same family.
func (m *RefreshTokenManager) Rotate(ctx context.Context, plainToken string) (string, *RefreshTokenRecord, error) {
	if plainToken == "" {
		return "", nil, ErrRefreshTokenInvalid
	}
	hash := hashRefreshToken(plainToken)
	rec, err := m.store.FindByHash(ctx, hash)
	if err != nil {
		return "", nil, ErrRefreshTokenInvalid
	}
	if rec.Used {
		// Stolen token replay detected -> revoke entire token family immediately!
		_ = m.store.RevokeFamily(ctx, rec.FamilyID)
		return "", nil, ErrRefreshTokenReused
	}
	if rec.Revoked || time.Now().After(rec.ExpiresAt) {
		return "", nil, ErrRefreshTokenInvalid
	}
	if err := m.store.MarkUsed(ctx, hash); err != nil {
		return "", nil, err
	}
	return m.issueInFamily(ctx, rec.Subject, rec.FamilyID, rec.Meta)
}

// Revoke revokes the token family associated with plainToken (single-session logout).
func (m *RefreshTokenManager) Revoke(ctx context.Context, plainToken string) error {
	if plainToken == "" {
		return nil
	}
	rec, err := m.store.FindByHash(ctx, hashRefreshToken(plainToken))
	if err != nil {
		return nil
	}
	return m.store.RevokeFamily(ctx, rec.FamilyID)
}

// RevokeAll revokes every refresh token issued for subject (logout all devices).
func (m *RefreshTokenManager) RevokeAll(ctx context.Context, subject string) error {
	return m.store.RevokeSubject(ctx, subject)
}

func (m *RefreshTokenManager) issueInFamily(ctx context.Context, subject, familyID string, meta map[string]any) (string, *RefreshTokenRecord, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", nil, err
	}
	plain := "frt_" + base64.RawURLEncoding.EncodeToString(raw)
	now := time.Now().UTC()
	rec := &RefreshTokenRecord{
		TokenHash: hashRefreshToken(plain),
		FamilyID:  familyID,
		Subject:   subject,
		Meta:      meta,
		IssuedAt:  now,
		ExpiresAt: now.Add(m.ttl),
	}
	if err := m.store.Save(ctx, rec); err != nil {
		return "", nil, err
	}
	return plain, rec, nil
}

func hashRefreshToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

func newRefreshFamilyID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "fam_" + hex.EncodeToString(b[:])
}

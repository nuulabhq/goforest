package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

/* ───────────────────────── AES-256-GCM Authenticated Encryption ───────────────────────── */

// Cipher provides authenticated symmetric encryption (AES-256-GCM) with random
// 96-bit nonces, optional Additional Authenticated Data (AAD), and seamless key
// rotation via fallback decryption keys (NestJS Encryption & Hashing equivalent).
type Cipher struct {
	primary   cipher.AEAD
	fallbacks []cipher.AEAD
}

// NewCipher creates an AES-256-GCM Cipher from a 32-byte primary key and optional
// older keys kept for decrypting legacy ciphertexts during key rotation.
func NewCipher(primaryKey []byte, fallbackKeys ...[]byte) (*Cipher, error) {
	p, err := newGCM(primaryKey)
	if err != nil {
		return nil, fmt.Errorf("auth: primary encryption key: %w", err)
	}
	fbs := make([]cipher.AEAD, 0, len(fallbackKeys))
	for i, k := range fallbackKeys {
		if len(k) == 0 {
			continue
		}
		aead, err := newGCM(k)
		if err != nil {
			return nil, fmt.Errorf("auth: fallback key %d: %w", i, err)
		}
		fbs = append(fbs, aead)
	}
	return &Cipher{primary: p, fallbacks: fbs}, nil
}

// NewCipherFromSecret derives a 32-byte AES-256 key from an arbitrary passphrase
// via SHA-256 (prefer NewCipher with a 32-byte CSPRNG key in production).
func NewCipherFromSecret(secret string, fallbackSecrets ...string) (*Cipher, error) {
	if len(secret) < 16 {
		return nil, errors.New("auth: encryption secret must be at least 16 bytes")
	}
	sum := sha256.Sum256([]byte(secret))
	fbs := make([][]byte, 0, len(fallbackSecrets))
	for _, s := range fallbackSecrets {
		if s != "" {
			fs := sha256.Sum256([]byte(s))
			fbs = append(fbs, fs[:])
		}
	}
	return NewCipher(sum[:], fbs...)
}

func newGCM(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("expected 32-byte AES-256 key, got %d bytes", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Encrypt encrypts plaintext with AES-256-GCM, prepending a fresh random nonce.
func (c *Cipher) Encrypt(plaintext []byte, aad ...[]byte) ([]byte, error) {
	nonce := make([]byte, c.primary.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	var ad []byte
	if len(aad) > 0 {
		ad = aad[0]
	}
	return c.primary.Seal(nonce, nonce, plaintext, ad), nil
}

// Decrypt authenticates and decrypts ciphertext, trying primary then fallback keys.
func (c *Cipher) Decrypt(ciphertext []byte, aad ...[]byte) ([]byte, error) {
	var ad []byte
	if len(aad) > 0 {
		ad = aad[0]
	}
	tryOpen := func(aead cipher.AEAD) ([]byte, error) {
		ns := aead.NonceSize()
		if len(ciphertext) < ns {
			return nil, errors.New("auth: ciphertext too short")
		}
		return aead.Open(nil, ciphertext[:ns], ciphertext[ns:], ad)
	}
	if pt, err := tryOpen(c.primary); err == nil {
		return pt, nil
	}
	for _, fb := range c.fallbacks {
		if pt, err := tryOpen(fb); err == nil {
			return pt, nil
		}
	}
	return nil, errors.New("auth: decryption failed (invalid ciphertext or key)")
}

// EncryptString encrypts s and returns a URL-safe base64 string.
func (c *Cipher) EncryptString(s string, aad ...[]byte) (string, error) {
	raw, err := c.Encrypt([]byte(s), aad...)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// DecryptString decodes a base64url ciphertext string and decrypts it.
func (c *Cipher) DecryptString(encoded string, aad ...[]byte) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("auth: invalid base64 ciphertext: %w", err)
	}
	pt, err := c.Decrypt(raw, aad...)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}

/* ───────────────────────── HMAC & CSPRNG Helpers ───────────────────────── */

// SignHMAC computes a base64url HMAC-SHA256 signature for data.
func SignHMAC(secret, data []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(data)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// VerifyHMAC checks sig against HMAC-SHA256(secret, data) in constant time.
func VerifyHMAC(secret, data []byte, sig string) bool {
	expected := SignHMAC(secret, data)
	return subtle.ConstantTimeCompare([]byte(expected), []byte(sig)) == 1
}

// GenerateToken returns a cryptographically random URL-safe token with numBytes of entropy.
func GenerateToken(numBytes int) (string, error) {
	if numBytes <= 0 {
		numBytes = 32
	}
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

/* ───────────────────────── Asymmetric Ed25519 (EdDSA) JWT ───────────────────────── */

var edDSAHeaderB64 = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"EdDSA","typ":"JWT"}`))

// EdDSAJWT signs and verifies asymmetric Ed25519 JWTs (ideal for microservices where
// only the auth service holds the private key and downstream services verify with the public key).
type EdDSAJWT struct {
	priv   ed25519.PrivateKey
	pub    ed25519.PublicKey
	issuer string
	ttl    time.Duration
}

// NewEdDSAJWT creates an Ed25519 JWT signer/verifier (priv may be nil for verify-only services).
func NewEdDSAJWT(pub ed25519.PublicKey, priv ed25519.PrivateKey, issuer string, ttl time.Duration) (*EdDSAJWT, error) {
	if len(pub) == 0 && len(priv) == ed25519.PrivateKeySize {
		pub = priv.Public().(ed25519.PublicKey)
	}
	if len(pub) != ed25519.PublicKeySize {
		return nil, errors.New("auth: valid Ed25519 public key required")
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	return &EdDSAJWT{priv: priv, pub: pub, issuer: issuer, ttl: ttl}, nil
}

// Sign issues an EdDSA-signed JWT.
func (j *EdDSAJWT) Sign(c Claims) (string, error) {
	if len(j.priv) != ed25519.PrivateKeySize {
		return "", errors.New("auth: EdDSAJWT configured as verify-only (no private key)")
	}
	now := time.Now().UTC()
	if c.IssuedAt == 0 {
		c.IssuedAt = now.Unix()
	}
	if c.ExpiresAt == 0 {
		c.ExpiresAt = now.Add(j.ttl).Unix()
	}
	if c.Issuer == "" {
		c.Issuer = j.issuer
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	signingInput := edDSAHeaderB64 + "." + base64.RawURLEncoding.EncodeToString(payload)
	sig := ed25519.Sign(j.priv, []byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// Verify verifies an EdDSA JWT using only the public key.
func (j *EdDSAJWT) Verify(token string) (*Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("auth: malformed JWT")
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("auth: invalid JWT header")
	}
	var hdr struct {
		Alg string `json:"alg"`
	}
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil || hdr.Alg != "EdDSA" {
		return nil, errors.New("auth: expected EdDSA JWT")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !ed25519.Verify(j.pub, []byte(parts[0]+"."+parts[1]), sig) {
		return nil, errors.New("auth: invalid EdDSA JWT signature")
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("auth: invalid JWT payload")
	}
	var claims Claims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, errors.New("auth: invalid JWT claims")
	}
	if claims.ExpiresAt > 0 && time.Now().UTC().Unix() >= claims.ExpiresAt {
		return nil, errors.New("auth: JWT expired")
	}
	if j.issuer != "" && claims.Issuer != j.issuer {
		return nil, errors.New("auth: invalid JWT issuer")
	}
	return &claims, nil
}

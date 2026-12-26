package identity

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint/services"
)

// PasskeyAccount binds discoverable credentials to a server-side account.
// Use a stable, unique, random handle of 1–64 bytes, independent of email.
type PasskeyAccount struct {
	User        services.User
	Handle      []byte
	Credentials []webauthn.Credential
}

func (a PasskeyAccount) WebAuthnID() []byte { return a.Handle }
func (a PasskeyAccount) WebAuthnName() string {
	if a.User.Email != "" {
		return a.User.Email
	}
	return a.User.ID
}
func (a PasskeyAccount) WebAuthnDisplayName() string                { return a.WebAuthnName() }
func (a PasskeyAccount) WebAuthnCredentials() []webauthn.Credential { return a.Credentials }

func (a PasskeyAccount) valid() bool {
	return a.User.ID != "" && len(a.Handle) > 0 && len(a.Handle) <= 64
}

type PasskeyOptions struct {
	Config webauthn.Config
	// Sessions holds single-use enrollment challenges. Set it to the same
	// shared store as services.Options.Sessions when running multiple servers.
	// The default is local to this provider.
	Sessions services.SessionStore
	// Lookup must return the current active account for this credential and handle.
	Lookup func(ctx context.Context, credentialID, handle []byte) (PasskeyAccount, error)
	// Account loads a verified user's handle and existing credentials for enrollment.
	// Leave nil to support sign-in only.
	Account func(ctx context.Context, user services.User) (PasskeyAccount, error)
	// Save must atomically enforce credential ID uniqueness on enrollment. On
	// login, update only a still-active credential of this account and reject
	// stale nonzero signature counters. Persist the complete credential.
	Save func(ctx context.Context, user services.User, credential webauthn.Credential, enroll bool) error
}

type passkeyEnrollment struct {
	UserID, TenantID string
	Session          webauthn.SessionData
}

// Passkeys provides discoverable WebAuthn sign-in with user verification.
type Passkeys struct {
	opts PasskeyOptions
	rp   *webauthn.WebAuthn
}

var _ services.Provider = (*Passkeys)(nil)

func NewPasskeys(opts PasskeyOptions) (*Passkeys, error) {
	cfg := &opts.Config
	if opts.Lookup == nil || opts.Save == nil || cfg.RPID == "" || strings.ContainsAny(cfg.RPID, "*/:@?# ") || cfg.RPDisplayName == "" || len(cfg.RPOrigins) == 0 {
		return nil, errors.New("passkeys require a relying party ID, name, allowed origins, Lookup and Save")
	}
	if cfg.RPAllowCrossOrigin || cfg.EncodeUserIDAsString {
		return nil, errors.New("passkeys require same-origin ceremonies and binary user handles")
	}
	cfg.RPOrigins = slices.Clone(cfg.RPOrigins)
	cfg.RPOpaqueOrigins = slices.Clone(cfg.RPOpaqueOrigins)
	for _, origin := range cfg.RPOrigins {
		u, err := url.Parse(origin)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(origin, "*?#") ||
			(u.Scheme != "https" && !(u.Scheme == "http" && slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, u.Hostname()))) {
			return nil, errors.New("passkeys require explicit HTTPS origins or local development origins")
		}
	}
	cfg.AuthenticatorSelection.UserVerification = protocol.VerificationRequired
	rp, err := webauthn.New(cfg)
	if err != nil {
		return nil, err
	}
	if opts.Sessions == nil {
		opts.Sessions = services.NewMemorySessionStore()
	}
	return &Passkeys{opts: opts, rp: rp}, nil
}

func (p *Passkeys) Begin(_ context.Context, _ json.RawMessage) (any, []byte, error) {
	challenge, session, err := p.rp.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return nil, nil, err
	}
	state, err := json.Marshal(session)
	return challenge, state, err
}

var errPasskey = errors.New("passkey verification failed")

// Complete accepts the JSON returned by PublicKeyCredential.toJSON(). The
// services server consumes the secret state once before invoking this method.
func (p *Passkeys) Complete(ctx context.Context, secret []byte, response json.RawMessage) (services.User, error) {
	var session webauthn.SessionData
	if json.Unmarshal(secret, &session) != nil || session.UserVerification != protocol.VerificationRequired || session.RelyingPartyID != p.opts.Config.RPID {
		return services.User{}, errPasskey
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(response)
	if err != nil {
		return services.User{}, errPasskey
	}
	user, credential, err := p.rp.ValidatePasskeyLogin(func(id, handle []byte) (webauthn.User, error) {
		account, e := p.opts.Lookup(ctx, id, handle)
		if e != nil || !account.valid() || !bytes.Equal(handle, account.Handle) {
			return nil, errPasskey
		}
		return account, nil
	}, session, parsed)
	if err != nil || credential == nil || credential.Authenticator.CloneWarning {
		return services.User{}, errPasskey
	}
	account := user.(PasskeyAccount)
	if err := p.opts.Save(ctx, account.User, *credential, false); err != nil {
		return services.User{}, err
	}
	return account.User, nil
}

type passkeyCompletion struct {
	ID       string          `json:"id"`
	Response json.RawMessage `json:"response"`
}

// RegisterEnrollment mounts POST /auth/passkeys/enroll/begin and /complete.
// verifiedUser must enforce recent authentication, CSRF protection and the
// current tenant on both requests. Replicas must share the enrollment store.
func (p *Passkeys) RegisterEnrollment(r *forest.Router, verifiedUser func(*forest.Ctx) (services.User, error)) error {
	if r == nil || verifiedUser == nil || p.opts.Account == nil {
		return errors.New("passkey enrollment requires a router, verified user and Account")
	}
	load := func(c *forest.Ctx) (PasskeyAccount, error) {
		c.SetHeader("Cache-Control", "private, no-store")
		user, err := verifiedUser(c)
		if err != nil || user.ID == "" {
			return PasskeyAccount{}, forest.Unauthorized("recent authentication required")
		}
		a, err := p.opts.Account(c.Context(), user)
		if err != nil || !a.valid() || a.User.ID != user.ID || a.User.TenantID != user.TenantID {
			return PasskeyAccount{}, forest.Forbidden("account unavailable")
		}
		return a, nil
	}
	purpose := "passkey-enroll:" + p.opts.Config.RPID
	g := r.Group("/auth/passkeys/enroll", forest.BodyLimit(64<<10))
	g.POST("/begin", forest.StrictJSON(func(c *forest.Ctx, _ struct{}) (any, error) {
		a, err := load(c)
		if err != nil {
			return nil, err
		}
		challenge, session, err := p.rp.BeginRegistration(a,
			webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired),
			webauthn.WithExclusions(webauthn.Credentials(a.Credentials).CredentialDescriptors()))
		if err != nil {
			return nil, forest.BadRequest("cannot begin passkey enrollment")
		}
		deadline := time.Now().Add(5 * time.Minute)
		if session.Expires.IsZero() || session.Expires.After(deadline) {
			session.Expires = deadline
		}
		id := rand.Text() + rand.Text()
		state, err := json.Marshal(passkeyEnrollment{UserID: a.User.ID, TenantID: a.User.TenantID, Session: *session})
		if err != nil {
			return nil, forest.InternalServerError("cannot prepare passkey enrollment")
		}
		if err := services.PutChallenge(c.Context(), p.opts.Sessions, purpose, id, state, time.Until(session.Expires)); err != nil {
			return nil, err
		}
		return map[string]any{"id": id, "challenge": challenge}, nil
	}))
	g.POST("/complete", forest.StrictJSON(func(c *forest.Ctx, in passkeyCompletion) (map[string]bool, error) {
		a, err := load(c)
		if err != nil {
			return nil, err
		}
		state, err := services.TakeChallenge(c.Context(), p.opts.Sessions, purpose, in.ID)
		if err != nil {
			return nil, err
		}
		invalid := forest.BadRequest("passkey enrollment failed")
		var entry passkeyEnrollment
		if json.Unmarshal(state, &entry) != nil || entry.UserID != a.User.ID || entry.TenantID != a.User.TenantID ||
			!time.Now().Before(entry.Session.Expires) || !bytes.Equal(entry.Session.UserID, a.Handle) ||
			entry.Session.RelyingPartyID != p.opts.Config.RPID || entry.Session.UserVerification != protocol.VerificationRequired {
			return nil, invalid
		}
		parsed, err := protocol.ParseCredentialCreationResponseBytes(in.Response)
		if err != nil {
			return nil, invalid
		}
		credential, err := p.rp.CreateCredential(a, entry.Session, parsed)
		if err != nil {
			return nil, invalid
		}
		for _, existing := range a.Credentials {
			if bytes.Equal(existing.ID, credential.ID) {
				return nil, invalid
			}
		}
		if err := p.opts.Save(c.Context(), a.User, *credential, true); err != nil {
			return nil, invalid
		}
		return map[string]bool{"ok": true}, nil
	}))
	return nil
}

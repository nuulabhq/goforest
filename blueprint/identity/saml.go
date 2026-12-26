package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/crewjam/saml"
	"github.com/nuulabhq/goforest/blueprint/services"
)

type SAMLOptions struct {
	// ServiceProvider must contain trusted IdP metadata and signing
	// certificates. Supply Sessions or a shared ReplayCache across instances.
	// Treat the metadata and keys as immutable after construction.
	ServiceProvider *saml.ServiceProvider
	// Sessions atomically consumes verified assertions across replicas.
	// Leave ServiceProvider.ReplayCache unset when using this option.
	Sessions services.SessionStore
	// Resolve maps a verified issuer and subject to an active local account.
	// Check NameID format and tenancy before granting application roles.
	Resolve func(context.Context, *saml.Assertion) (services.User, error)
}

// SAML supports SP-initiated SSO via Redirect requests and POST responses.
// Bind the returned challenge ID to the initiating browser. The application's
// HTTPS ACS must forward SAMLResponse and RelayState to the provider completion
// endpoint using that ID, never take an ID or redirect URL from RelayState.
type SAML struct {
	sp       saml.ServiceProvider
	sessions services.SessionStore
	resolve  func(context.Context, *saml.Assertion) (services.User, error)
}

var _ services.Provider = (*SAML)(nil)

func NewSAML(opts SAMLOptions) (*SAML, error) {
	if opts.ServiceProvider == nil || opts.Resolve == nil {
		return nil, errors.New("SAML requires a service provider and account resolver")
	}
	sp := *opts.ServiceProvider
	if sp.EntityID == "" || sp.IDPMetadata == nil || sp.IDPMetadata.EntityID == "" || !samlEndpoint(&sp.AcsURL) || !samlSigningCertificate(sp.IDPMetadata) {
		return nil, errors.New("SAML requires a service provider entity ID, HTTPS ACS and trusted IdP signing metadata")
	}
	sso, err := url.Parse(sp.GetSSOBindingLocation(saml.HTTPRedirectBinding))
	if err != nil || !samlEndpoint(sso) {
		return nil, errors.New("SAML requires an HTTPS IdP redirect endpoint")
	}
	if sp.AllowIDPInitiated || sp.ValidateRequestID != nil || sp.ValidateAudienceRestriction != nil || sp.SignatureVerifier != nil ||
		sp.IDPCertificate != nil || sp.IDPCertificateFingerprint != nil || sp.IgnoreCertificateExpiry {
		return nil, errors.New("SAML requires SP-initiated requests and standard metadata signature, request and audience verification")
	}
	sp.RejectExpiredIDPMetadata = true
	sp.RejectSHA1Signatures = true
	sp.RejectUnknownConditions = true
	sp.RejectCBCEncryption = true
	sp.LimitRelayStateLength = true
	if opts.Sessions != nil && sp.ReplayCache != nil {
		return nil, errors.New("choose either Sessions or a custom SAML ReplayCache")
	}
	if opts.Sessions == nil && sp.ReplayCache == nil {
		sp.ReplayCache = &samlReplayCache{entries: make(map[string]time.Time)}
	}
	return &SAML{sp: sp, sessions: opts.Sessions, resolve: opts.Resolve}, nil
}

func samlEndpoint(u *url.URL) bool {
	return u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}

func samlSigningCertificate(metadata *saml.EntityDescriptor) bool {
	for _, role := range metadata.IDPSSODescriptors {
		for _, key := range role.KeyDescriptors {
			if key.Use != "" && key.Use != "signing" {
				continue
			}
			for _, cert := range key.KeyInfo.X509Data.X509Certificates {
				der, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(cert.Data), ""))
				if err != nil {
					continue
				}
				if _, err := x509.ParseCertificate(der); err == nil {
					return true
				}
			}
		}
	}
	return false
}

type samlPending struct {
	RequestID  string
	RelayState string
}

func (s *SAML) Begin(_ context.Context, _ json.RawMessage) (any, []byte, error) {
	req, err := s.sp.MakeAuthenticationRequest(s.sp.GetSSOBindingLocation(saml.HTTPRedirectBinding), saml.HTTPRedirectBinding, saml.HTTPPostBinding)
	if err != nil {
		return nil, nil, err
	}
	state := samlPending{RequestID: req.ID, RelayState: rand.Text() + rand.Text()}
	location, err := req.Redirect(state.RelayState, &s.sp)
	if err != nil {
		return nil, nil, err
	}
	secret, err := json.Marshal(state)
	return map[string]string{"url": location.String(), "relay_state": state.RelayState}, secret, err
}

func (s *SAML) Complete(ctx context.Context, secret []byte, response json.RawMessage) (services.User, error) {
	var state samlPending
	var payload struct {
		SAMLResponse string `json:"saml_response"`
		RelayState   string `json:"relay_state"`
	}
	invalid := errors.New("SAML authentication failed")
	if json.Unmarshal(secret, &state) != nil || state.RequestID == "" || state.RelayState == "" || len(response) > 64<<10 ||
		json.Unmarshal(response, &payload) != nil || payload.RelayState != state.RelayState || payload.SAMLResponse == "" {
		return services.User{}, invalid
	}
	raw, err := base64.StdEncoding.DecodeString(payload.SAMLResponse)
	if err != nil {
		return services.User{}, invalid
	}
	// crewjam checks the signature, request and subject confirmation IDs,
	// recipient, issuer, audience, time bounds and assertion replay.
	// The replay cache interface lacks a context. Attach the current request
	// to a copy so concurrent calls never share deadlines or mutate s.sp.
	sp := s.sp
	if s.sessions != nil {
		sp.ReplayCache = sharedSAMLReplay{ctx: ctx, store: s.sessions, scope: sp.EntityID + "\x00" + sp.IDPMetadata.EntityID}
	}
	assertion, err := sp.ParseXMLResponse(raw, []string{state.RequestID}, sp.AcsURL)
	if err != nil || assertion == nil || assertion.Subject == nil || assertion.Subject.NameID == nil || strings.TrimSpace(assertion.Subject.NameID.Value) == "" {
		return services.User{}, invalid
	}
	user, err := s.resolve(ctx, assertion)
	if err != nil || user.ID == "" {
		return services.User{}, invalid
	}
	return user, nil
}

type sharedSAMLReplay struct {
	ctx   context.Context
	store services.SessionStore
	scope string
}

func (c sharedSAMLReplay) Consume(id string, until time.Time) error {
	// Retain the record through the expiry boundary even on stores with
	// millisecond precision. A store outage must reject the assertion.
	ttl := time.Until(until.Add(time.Second))
	if ttl <= 0 {
		return saml.ErrExpired
	}
	sum := sha256.Sum256([]byte(c.scope + "\x00" + id))
	ok, err := c.store.CompareAndSwap(c.ctx, "saml:"+hex.EncodeToString(sum[:]), nil, []byte{1}, ttl)
	if err != nil {
		return errors.New("SAML replay store unavailable")
	}
	if !ok {
		return saml.ErrAssertionReplayed
	}
	return nil
}

// Never evict a live assertion to make space for another one.
type samlReplayCache struct {
	mu      sync.Mutex
	entries map[string]time.Time
}

func (c *samlReplayCache) Consume(id string, until time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if expires, ok := c.entries[id]; ok && !now.After(expires) {
		return saml.ErrAssertionReplayed
	}
	if len(c.entries) >= 16384 {
		for key, expires := range c.entries {
			if now.After(expires) {
				delete(c.entries, key)
			}
		}
		if len(c.entries) >= 16384 {
			return errors.New("SAML replay cache at capacity")
		}
	}
	c.entries[id] = until
	return nil
}

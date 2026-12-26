// Package identity connects SDK logins to application-owned account directories.
// Use the issuer and stable subject to map accounts. Provider metadata and
// user-supplied organization names never become role grants automatically.
package identity

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/nuulabhq/goforest/blueprint/services"
	"golang.org/x/oauth2"
)

var errLogin = errors.New("identity verification failed")

// OAuth implements the authorization code flow with a server-held PKCE verifier.
// Resolve must request the provider's own profile and map its immutable account
// ID to an allowed local account. Never accept the profile from the browser.
type OAuth struct {
	config  oauth2.Config
	resolve func(context.Context, *oauth2.Token, string) (services.User, error)
}
type oauthSecret struct{ State, Verifier, Nonce string }
type Redirect struct {
	URL   string `json:"url"`
	State string `json:"state"`
}

func originOK(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}
func checkConfig(c oauth2.Config) error {
	if c.ClientID == "" || !originOK(c.RedirectURL) || !originOK(c.Endpoint.AuthURL) || !originOK(c.Endpoint.TokenURL) {
		return errors.New("configure a client ID and fixed HTTPS endpoints and redirect URI")
	}
	return nil
}

func NewOAuth(config oauth2.Config, resolve func(context.Context, *http.Client) (services.User, error)) (*OAuth, error) {
	if err := checkConfig(config); err != nil {
		return nil, err
	}
	if resolve == nil {
		return nil, errors.New("account resolver required")
	}
	config.Scopes = slices.Clone(config.Scopes)
	return &OAuth{config: config, resolve: func(ctx context.Context, tok *oauth2.Token, _ string) (services.User, error) {
		client := config.Client(ctx, tok)
		client.Timeout = 12 * time.Second
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return resolve(ctx, client)
	}}, nil
}

// OIDCOptions pins provider discovery, redirect and local account resolution.
type OIDCOptions struct {
	Issuer, ClientID, ClientSecret, RedirectURL string
	Scopes                                      []string
	Resolve                                     func(context.Context, *oidc.IDToken) (services.User, error)
}

func NewOIDC(ctx context.Context, options OIDCOptions) (*OAuth, error) {
	if !originOK(options.Issuer) || options.Resolve == nil {
		return nil, errors.New("trusted HTTPS issuer and resolver required")
	}
	provider, err := oidc.NewProvider(ctx, options.Issuer)
	if err != nil {
		return nil, err
	}
	var metadata struct {
		JWKS string `json:"jwks_uri"`
	}
	if provider.Claims(&metadata) != nil || !originOK(metadata.JWKS) {
		return nil, errors.New("OIDC discovery requires an HTTPS key set URL")
	}
	config := oauth2.Config{ClientID: options.ClientID, ClientSecret: options.ClientSecret, RedirectURL: options.RedirectURL, Endpoint: provider.Endpoint(), Scopes: slices.Clone(options.Scopes)}
	if err := checkConfig(config); err != nil {
		return nil, err
	}
	if !slices.Contains(config.Scopes, oidc.ScopeOpenID) {
		config.Scopes = append(config.Scopes, oidc.ScopeOpenID)
	}
	verifier := provider.Verifier(&oidc.Config{ClientID: config.ClientID})
	return &OAuth{config: config, resolve: func(ctx context.Context, tok *oauth2.Token, nonce string) (services.User, error) {
		raw, _ := tok.Extra("id_token").(string)
		id, err := verifier.Verify(ctx, raw)
		if err != nil || id.Subject == "" || nonce == "" || subtle.ConstantTimeCompare([]byte(nonce), []byte(id.Nonce)) != 1 {
			return services.User{}, errLogin
		}
		var claims struct {
			AuthorizedParty string `json:"azp"`
		}
		if id.Claims(&claims) != nil || (len(id.Audience) > 1 || claims.AuthorizedParty != "") && claims.AuthorizedParty != config.ClientID {
			return services.User{}, errLogin
		}
		if id.AccessTokenHash != "" && id.VerifyAccessToken(tok.AccessToken) != nil {
			return services.User{}, errLogin
		}
		return options.Resolve(ctx, id)
	}}, nil
}

func (a *OAuth) Begin(ctx context.Context, _ json.RawMessage) (any, []byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	state := oauthSecret{State: rand.Text(), Verifier: oauth2.GenerateVerifier(), Nonce: rand.Text()}
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(state.Verifier)}
	if slices.Contains(a.config.Scopes, oidc.ScopeOpenID) {
		opts = append(opts, oidc.Nonce(state.Nonce))
	}
	secret, err := json.Marshal(state)
	return Redirect{URL: a.config.AuthCodeURL(state.State, opts...), State: state.State}, secret, err
}
func (a *OAuth) Complete(ctx context.Context, secret []byte, response json.RawMessage) (services.User, error) {
	var flow oauthSecret
	var callback struct{ Code, State string }
	if json.Unmarshal(secret, &flow) != nil || json.Unmarshal(response, &callback) != nil || flow.State == "" || flow.Verifier == "" || callback.Code == "" || subtle.ConstantTimeCompare([]byte(callback.State), []byte(flow.State)) != 1 {
		return services.User{}, errLogin
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tok, err := a.config.Exchange(ctx, callback.Code, oauth2.VerifierOption(flow.Verifier))
	if err != nil || !tok.Valid() {
		return services.User{}, errLogin
	}
	return a.resolve(ctx, tok, flow.Nonce)
}

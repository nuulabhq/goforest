package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nuulabhq/goforest"
)

// OAuth2Profile holds the normalized user profile returned after OAuth2 token exchange
// and UserInfo fetch (passport-google-oauth20 / passport-github2 equivalent).
type OAuth2Profile struct {
	Provider     string         `json:"provider"`
	ID           string         `json:"id"`
	Email        string         `json:"email,omitempty"`
	Name         string         `json:"name,omitempty"`
	AvatarURL    string         `json:"avatar_url,omitempty"`
	AccessToken  string         `json:"-"`
	RefreshToken string         `json:"-"`
	TokenType    string         `json:"-"`
	ExpiresIn    int            `json:"-"`
	Raw          map[string]any `json:"raw,omitempty"`
}

// OAuth2Config configures a pure-Go OAuth2 Authorization Code + PKCE (S256) Passport Strategy.
type OAuth2Config struct {
	Name         string // strategy name, e.g. "google", "github", "discord"
	ClientID     string
	ClientSecret string
	AuthURL      string
	TokenURL     string
	UserInfoURL  string
	RedirectURL  string
	Scopes       []string
	// StateSecret signs the stateless HttpOnly state+PKCE cookie (required; defaults to ClientSecret).
	StateSecret  string
	CookieSecure bool
	UsePKCE      *bool // defaults to true (S256)
	HTTPClient   *http.Client
	// ExtraAuthParams appends provider-specific query params (e.g. access_type=offline, prompt=consent).
	ExtraAuthParams map[string]string
	// Validate maps the fetched OAuth2Profile into your application's user object.
	Validate func(ctx *forest.Ctx, profile *OAuth2Profile) (any, error)
}

// OAuth2Strategy implements pure-Go OAuth2 Authorization Code + PKCE social login.
type OAuth2Strategy struct {
	cfg    OAuth2Config
	client *http.Client
	pkce   bool
	secret string
}

// NewOAuth2Strategy constructs an OAuth2Strategy ready for Passport registration.
func NewOAuth2Strategy(cfg OAuth2Config) *OAuth2Strategy {
	c := cfg.HTTPClient
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Second}
	}
	usePKCE := true
	if cfg.UsePKCE != nil {
		usePKCE = *cfg.UsePKCE
	}
	secret := cfg.StateSecret
	if secret == "" {
		secret = cfg.ClientSecret
	}
	return &OAuth2Strategy{
		cfg:    cfg,
		client: c,
		pkce:   usePKCE,
		secret: secret,
	}
}

// Name returns the strategy name (e.g. "google", "github").
func (s *OAuth2Strategy) Name() string { return s.cfg.Name }

func (s *OAuth2Strategy) stateCookieName() string {
	return "forest_oauth2_" + s.cfg.Name
}

// BeginAuth initiates the OAuth2 redirect flow, issuing a signed HttpOnly state + PKCE cookie
// and redirecting the browser to the provider's consent screen.
func (s *OAuth2Strategy) BeginAuth(ctx *forest.Ctx) error {
	if s.cfg.AuthURL == "" || s.cfg.ClientID == "" {
		return forest.InternalServerError("oauth2 strategy %q missing AuthURL or ClientID", s.cfg.Name)
	}
	state := randomURLToken(24)
	verifier := ""
	if s.pkce {
		verifier = randomURLToken(32)
	}

	cookiePayload := state + "|" + verifier
	ctx.SetSignedCookie(&http.Cookie{
		Name:     s.stateCookieName(),
		Value:    cookiePayload,
		Path:     "/",
		MaxAge:   600,
		HttpOnly: true,
		Secure:   s.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	}, s.secret)

	u, err := url.Parse(s.cfg.AuthURL)
	if err != nil {
		return forest.InternalServerError("invalid oauth2 AuthURL: %v", err)
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", s.cfg.ClientID)
	if s.cfg.RedirectURL != "" {
		q.Set("redirect_uri", s.cfg.RedirectURL)
	}
	if len(s.cfg.Scopes) > 0 {
		q.Set("scope", strings.Join(s.cfg.Scopes, " "))
	}
	q.Set("state", state)
	if s.pkce {
		sum := sha256.Sum256([]byte(verifier))
		q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
		q.Set("code_challenge_method", "S256")
	}
	for k, v := range s.cfg.ExtraAuthParams {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	return ctx.Redirect(http.StatusFound, u.String())
}

// Authenticate handles the OAuth2 callback request: verifies the signed CSRF state cookie,
// exchanges the authorization code (+ PKCE verifier) for tokens, fetches UserInfo, and runs Validate.
func (s *OAuth2Strategy) Authenticate(ctx *forest.Ctx) (any, error) {
	if errParam := strings.TrimSpace(ctx.Query("error")); errParam != "" {
		desc := strings.TrimSpace(ctx.Query("error_description"))
		if desc != "" {
			return nil, forest.Unauthorized("oauth2 provider error %s: %s", errParam, desc)
		}
		return nil, forest.Unauthorized("oauth2 provider error: %s", errParam)
	}
	code := strings.TrimSpace(ctx.Query("code"))
	gotState := strings.TrimSpace(ctx.Query("state"))
	if code == "" || gotState == "" {
		return nil, forest.Unauthorized("missing oauth2 code or state")
	}

	rawCookie, err := ctx.SignedCookie(s.stateCookieName(), s.secret)
	ctx.ClearCookie(s.stateCookieName())
	if err != nil {
		return nil, forest.Unauthorized("invalid or missing oauth2 state cookie")
	}
	wantState, verifier, _ := strings.Cut(rawCookie, "|")
	if wantState == "" || wantState != gotState {
		return nil, forest.Unauthorized("oauth2 state mismatch")
	}

	tokRes, err := s.exchangeCode(ctx.Context(), code, verifier)
	if err != nil {
		return nil, forest.Unauthorized("oauth2 token exchange failed: %v", err)
	}

	profile := &OAuth2Profile{
		Provider:     s.cfg.Name,
		AccessToken:  tokRes.AccessToken,
		RefreshToken: tokRes.RefreshToken,
		TokenType:    tokRes.TokenType,
		ExpiresIn:    tokRes.ExpiresIn,
	}
	if s.cfg.UserInfoURL != "" {
		if err := s.fetchUserInfo(ctx.Context(), tokRes.AccessToken, profile); err != nil {
			return nil, forest.Unauthorized("oauth2 userinfo failed: %v", err)
		}
	}

	if s.cfg.Validate != nil {
		user, err := s.cfg.Validate(ctx, profile)
		if err != nil {
			var httpErr *forest.HTTPError
			if errors.As(err, &httpErr) {
				return nil, httpErr
			}
			return nil, forest.Unauthorized("%v", err)
		}
		if user == nil {
			return nil, forest.Unauthorized("oauth2 user rejected")
		}
		return user, nil
	}
	return profile, nil
}

type oauth2TokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
	ErrorDesc    string `json:"error_description"`
}

func (s *OAuth2Strategy) exchangeCode(ctx context.Context, code, verifier string) (*oauth2TokenResponse, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("client_id", s.cfg.ClientID)
	if s.cfg.ClientSecret != "" {
		form.Set("client_secret", s.cfg.ClientSecret)
	}
	if s.cfg.RedirectURL != "" {
		form.Set("redirect_uri", s.cfg.RedirectURL)
	}
	if s.pkce && verifier != "" {
		form.Set("code_verifier", verifier)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("token endpoint HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out oauth2TokenResponse
	if err := json.Unmarshal(body, &out); err != nil {
		// Fallback for providers that return form-encoded token bodies
		vals, pErr := url.ParseQuery(string(body))
		if pErr != nil || vals.Get("access_token") == "" {
			return nil, fmt.Errorf("decode token response: %w", err)
		}
		out.AccessToken = vals.Get("access_token")
		out.RefreshToken = vals.Get("refresh_token")
		out.TokenType = vals.Get("token_type")
	}
	if out.Error != "" {
		return nil, fmt.Errorf("%s: %s", out.Error, out.ErrorDesc)
	}
	if out.AccessToken == "" {
		return nil, errors.New("empty access_token in response")
	}
	return &out, nil
}

func (s *OAuth2Strategy) fetchUserInfo(ctx context.Context, accessToken string, profile *OAuth2Profile) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.cfg.UserInfoURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("userinfo HTTP %d", resp.StatusCode)
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return err
	}
	profile.Raw = raw
	profile.ID = firstString(raw, "sub", "id")
	profile.Email = firstString(raw, "email")
	profile.Name = firstString(raw, "name", "login", "username", "global_name")
	profile.AvatarURL = firstString(raw, "picture", "avatar_url", "avatar")
	return nil
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			switch tv := v.(type) {
			case string:
				if strings.TrimSpace(tv) != "" {
					return strings.TrimSpace(tv)
				}
			case float64:
				return fmt.Sprintf("%.0f", tv)
			}
		}
	}
	return ""
}

func randomURLToken(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

/* ───────────────────────── Built-In Social Provider Presets ───────────────────────── */

// GoogleOAuth2Config returns a pre-configured Google OAuth2 + PKCE config.
func GoogleOAuth2Config(clientID, clientSecret, redirectURL, stateSecret string, validate func(*forest.Ctx, *OAuth2Profile) (any, error)) OAuth2Config {
	return OAuth2Config{
		Name:         "google",
		ClientID:     clientID,
		ClientSecret: clientSecret,
		AuthURL:      "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL:     "https://oauth2.googleapis.com/token",
		UserInfoURL:  "https://openidconnect.googleapis.com/v1/userinfo",
		RedirectURL:  redirectURL,
		Scopes:       []string{"openid", "email", "profile"},
		StateSecret:  stateSecret,
		Validate:     validate,
	}
}

// GitHubOAuth2Config returns a pre-configured GitHub OAuth2 + PKCE config.
func GitHubOAuth2Config(clientID, clientSecret, redirectURL, stateSecret string, validate func(*forest.Ctx, *OAuth2Profile) (any, error)) OAuth2Config {
	return OAuth2Config{
		Name:         "github",
		ClientID:     clientID,
		ClientSecret: clientSecret,
		AuthURL:      "https://github.com/login/oauth/authorize",
		TokenURL:     "https://github.com/login/oauth/access_token",
		UserInfoURL:  "https://api.github.com/user",
		RedirectURL:  redirectURL,
		Scopes:       []string{"read:user", "user:email"},
		StateSecret:  stateSecret,
		Validate:     validate,
	}
}

// DiscordOAuth2Config returns a pre-configured Discord OAuth2 + PKCE config.
func DiscordOAuth2Config(clientID, clientSecret, redirectURL, stateSecret string, validate func(*forest.Ctx, *OAuth2Profile) (any, error)) OAuth2Config {
	return OAuth2Config{
		Name:         "discord",
		ClientID:     clientID,
		ClientSecret: clientSecret,
		AuthURL:      "https://discord.com/api/oauth2/authorize",
		TokenURL:     "https://discord.com/api/oauth2/token",
		UserInfoURL:  "https://discord.com/api/users/@me",
		RedirectURL:  redirectURL,
		Scopes:       []string{"identify", "email"},
		StateSecret:  stateSecret,
		Validate:     validate,
	}
}

// MountOAuth2Routes registers `GET <base>/<name>` (starts redirect) and
// `GET <base>/<name>/callback` (runs OAuth2Strategy via Passport AuthGuard and calls onSuccess).
func MountOAuth2Routes(r *forest.Router, basePath string, strat *OAuth2Strategy, onSuccess forest.HandlerFunc) {
	base := strings.TrimRight(basePath, "/")
	r.GET(base+"/"+strat.Name(), func(c *forest.Ctx) error {
		return strat.BeginAuth(c)
	}).Summary("Begin " + strat.Name() + " OAuth2 login").Tags("Auth")

	r.GET(base+"/"+strat.Name()+"/callback", onSuccess).
		Guards(AuthGuard(strat.Name())).
		Summary("Complete " + strat.Name() + " OAuth2 callback").Tags("Auth")
}

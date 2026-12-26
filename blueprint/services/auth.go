package services

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint/api"
)

type digest = [32]byte

func hash(v string) digest { return sha256.Sum256([]byte(v)) }
func validPasswordHash(hash string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil || n < 10000 || n > 2_000_000 {
		return false
	}
	salt, e := base64.RawStdEncoding.DecodeString(parts[2])
	key, f := base64.RawStdEncoding.DecodeString(parts[3])
	return e == nil && f == nil && len(salt) == 16 && len(key) == 32
}

// Session credentials are disclosed only at issuance and refresh.
type Session struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresAt    int64  `json:"expires_at"`
	User         User   `json:"user"`
}

func (s *Server) limit(next forest.HandlerFunc) forest.HandlerFunc {
	return func(c *forest.Ctx) error {
		c.SetHeader("Cache-Control", "no-store")
		c.SetHeader("Pragma", "no-cache")
		addr, _, err := net.SplitHostPort(c.Request().RemoteAddr)
		if err != nil {
			addr = "local"
		}
		if s.opts.ClientAddress != nil {
			addr = s.opts.ClientAddress(c)
		}
		allowed, err := s.allowAuth(c.Context(), "rate:"+fingerprint(addr), 30, time.Second)
		if err != nil {
			return err
		}
		if !allowed {
			c.SetHeader("Retry-After", "1")
			return forest.TooManyRequests("slow down sign-in requests")
		}
		return next(c)
	}
}
func (s *Server) registerAuth(r *forest.Router) {
	g := r.Group("/auth", s.limit, forest.BodyLimit(64<<10))
	if s.opts.Accounts != nil {
		s.registerAccounts(g)
	}
	g.POST("/sign-in", forest.StrictJSON(s.signIn))
	g.POST("/refresh", forest.StrictJSON(s.refresh))
	if s.opts.Push != nil {
		g.POST("/push", forest.StrictJSON(s.push))
	}
	g.POST("/switch", forest.StrictJSON(s.switchTenant))
	g.POST("/sign-out", forest.StrictJSON(s.signOut))
	g.GET("/user", s.user)
	g.GET("/devices", s.devices)
	g.DELETE("/devices/:id", s.revokeDevice)
	if s.opts.Anonymous {
		g.POST("/anonymous", s.anonymous)
	}
	if s.opts.SendMagic != nil {
		g.POST("/magic", forest.StrictJSON(s.magic))
		g.POST("/verify", forest.StrictJSON(s.verify))
	}
	if len(s.opts.Providers) > 0 {
		g.POST("/providers/:provider/begin", forest.StrictJSON(s.begin))
		g.POST("/providers/:provider/complete", forest.StrictJSON(s.complete))
	}
}

// SessionUser requires a live user session. Unlike Authenticate, it does
// not accept application service tokens or unauthenticated requests.
func (s *Server) SessionUser(c *forest.Ctx) (User, error) {
	if id, u, err := s.lookup(c); err != nil {
		return User{}, err
	} else if id != "" {
		return u, nil
	}
	return User{}, forest.Unauthorized("session required")
}

// Authenticate resolves a service session or delegates authentication
// to the application's existing credential verifier.
func (s *Server) Authenticate(c *forest.Ctx) (api.Principal, error) {
	if id, u, err := s.lookup(c); err != nil {
		return api.Principal{}, err
	} else if id != "" {
		return u.principal(), nil
	}
	if strings.HasPrefix(c.BearerToken(), "fs_") {
		return api.Principal{}, forest.Unauthorized("invalid session")
	}
	if s.opts.Hooks.Authenticate != nil {
		return s.opts.Hooks.Authenticate(c)
	}
	if c.Header("Authorization") == "" {
		return api.Principal{}, nil
	}
	return api.Principal{}, errors.New("session unavailable")
}

func (s *Server) user(c *forest.Ctx) error {
	if id, u, err := s.lookup(c); err != nil {
		return err
	} else if id != "" {
		return c.OK(u)
	}
	p, err := s.require(c)
	if err != nil {
		return err
	}
	return c.OK(User{ID: p.ID, TenantID: p.TenantID, Roles: append([]string{}, p.Roles...)})
}
func denied() (Session, error) { return Session{}, forest.Unauthorized("authentication failed") }

type credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Factor   string `json:"factor,omitempty"`
}

func (s *Server) signIn(c *forest.Ctx, r credentials) (Session, error) {
	if s.opts.Password == nil || r.Email == "" || r.Password == "" {
		return denied()
	}
	allowed, err := s.allowAuth(c.Context(), "password:"+mailboxDigest(r.Email), 12, 5*time.Second)
	if err != nil {
		return Session{}, err
	}
	if !allowed {
		c.SetHeader("Retry-After", "5")
		return Session{}, forest.TooManyRequests("slow down sign-in requests")
	}
	marker, err := s.resetMarker(c.Context(), r.Email)
	if err != nil {
		return Session{}, err
	}
	u, err := s.opts.Password(c.Context(), strings.TrimSpace(r.Email), r.Password)
	if err != nil {
		return denied()
	}
	return s.issue(c, u, r.Factor, loginGuard{email: r.Email, marker: marker})
}
func (s *Server) anonymous(c *forest.Ctx) error {
	sess, err := s.issue(c, User{ID: "guest-" + token()}, "", loginGuard{})
	if err != nil {
		return err
	}
	return c.OK(sess)
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}
type tenantRequest struct {
	RefreshToken string `json:"refresh_token"`
	TenantID     string `json:"tenant_id"`
}

func (s *Server) refresh(c *forest.Ctx, r refreshRequest) (Session, error) {
	return s.rotate(c, r.RefreshToken, "")
}
func (s *Server) switchTenant(c *forest.Ctx, r tenantRequest) (Session, error) {
	if s.opts.Resolve == nil || r.TenantID == "" {
		return denied()
	}
	return s.rotate(c, r.RefreshToken, r.TenantID)
}

type magicRequest struct {
	Email string `json:"email"`
}
type verifyRequest struct {
	Token  string `json:"token"`
	Factor string `json:"factor,omitempty"`
}

func (s *Server) magic(c *forest.Ctx, r magicRequest) (map[string]bool, error) {
	return s.deliver(c, "", strings.TrimSpace(r.Email), "")
}
func (s *Server) verify(c *forest.Ctx, r verifyRequest) (Session, error) {
	ch, ok, err := s.consume(c.Context(), r.Token, "")
	if err != nil {
		return Session{}, err
	}
	if !ok || ch.User.ID == "" {
		return denied()
	}
	if s.opts.Resolve != nil {
		u, err := s.opts.Resolve(c.Context(), ch.User, ch.User.TenantID)
		if err != nil || u.ID != ch.User.ID || u.TenantID != ch.User.TenantID || u.Email == "" || u.Email != ch.User.Email {
			return denied()
		}
		ch.User = u
	}
	return s.issue(c, ch.User, r.Factor, loginGuard{generation: &ch.Generation})
}
func (s *Server) begin(c *forest.Ctx, in json.RawMessage) (map[string]any, error) {
	name := c.Param("provider")
	p := s.opts.Providers[name]
	if p == nil || name == "" {
		return nil, forest.NotFound("provider not configured")
	}
	data, state, err := p.Begin(c.Context(), in)
	if err != nil || len(state) > 64<<10 {
		return nil, forest.BadRequest("cannot begin authentication")
	}
	id := token()
	err = s.reserve(c.Context(), name, id, challenge{Secret: state})
	return map[string]any{"id": id, "challenge": data}, err
}

type completion struct {
	ID       string          `json:"id"`
	Response json.RawMessage `json:"response"`
	Factor   string          `json:"factor,omitempty"`
}

func (s *Server) complete(c *forest.Ctx, in completion) (Session, error) {
	name := c.Param("provider")
	p := s.opts.Providers[name]
	ch, ok, err := s.consume(c.Context(), in.ID, name)
	if err != nil {
		return Session{}, err
	}
	if p == nil || !ok || len(in.Response) == 0 {
		return denied()
	}
	u, err := p.Complete(c.Context(), ch.Secret, in.Response)
	if err != nil {
		return denied()
	}
	return s.issue(c, u, in.Factor, loginGuard{})
}

type pushRegistration struct {
	Token    string `json:"token"`
	Platform string `json:"platform"`
}

func (s *Server) push(c *forest.Ctx, r pushRegistration) (map[string]bool, error) {
	id, u, err := s.lookup(c)
	if err != nil {
		return nil, err
	}
	if id == "" {
		return nil, forest.Unauthorized("session required")
	}
	if len(r.Platform) == 0 || len(r.Platform) > 32 || len(r.Token) > 4096 {
		return nil, forest.BadRequest("invalid push registration")
	}
	if err := s.opts.Push(c.Context(), u, id, r.Platform, r.Token); err != nil {
		return nil, forest.BadRequest("cannot register device")
	}
	return map[string]bool{"registered": true}, nil
}

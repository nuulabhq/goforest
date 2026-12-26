// Package services supplies optional SDK endpoints. Applications explicitly
// select trusted identity providers, file policy and channel membership.
package services

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/api"
	"github.com/nuulabhq/goforest/storage"
	"github.com/redis/go-redis/v9"
)

// User identifies a verified account in one active organization. Its roles
// and tenant are supplied only by trusted server-side code.
type User struct {
	ID       string   `json:"id"`
	Email    string   `json:"email"`
	Roles    []string `json:"roles"`
	TenantID string   `json:"tenant_id"`
}

func (u User) principal() api.Principal {
	return api.Principal{ID: u.ID, Roles: slices.Clone(u.Roles), TenantID: u.TenantID}
}

// Provider performs a challenge/response flow. Complete must verify all
// credentials and map the external identity to an application account.
// Secret state is never disclosed and can be consumed only once.
type Provider interface {
	Begin(context.Context, json.RawMessage) (challenge any, secret []byte, err error)
	Complete(context.Context, []byte, json.RawMessage) (User, error)
}

// Options are fixed at server creation. Password and provider sign-in,
// guest sessions, channels and direct PUTs are disabled unless configured.
type Options struct {
	// RegisterRoutes adds application-owned endpoints after the built-in routes.
	// Use SessionUser to require an active session before checking step-up proof.
	RegisterRoutes   func(*forest.Router, *Server) error
	Accounts         Accounts
	ValidatePassword func(string) error
	// Push receives a verified device ID and its platform push token. Empty
	// tokens remove a registration. No push credentials enter the browser.
	Push        func(ctx context.Context, user User, device, platform, token string) error
	Document    blueprint.Document
	Hooks       api.Options
	Password    func(context.Context, string, string) (User, error)
	Providers   map[string]Provider
	CheckFactor func(context.Context, User, string) error
	// SendMagic sends a one-use token to the owner of the supplied address.
	// Unknown addresses must return a zero User. Never log the token.
	SendMagic func(context.Context, string, string) (User, error)
	Anonymous bool
	// Resolve validates the account and loads fresh roles for magic link
	// verification, a refresh or an organization switch. Only return
	// memberships for this exact account.
	Resolve               func(context.Context, User, string) (User, error)
	AccessTTL, RefreshTTL time.Duration
	// Sessions defaults to local memory. Supply a common durable store to all replicas.
	Sessions SessionStore
	// ClientAddress may resolve a client behind an authenticated, trusted proxy.
	// Never trust arbitrary forwarded headers.
	ClientAddress func(*forest.Ctx) string
	// AuthorizeChannel grants listening or sending in a tenant-local room.
	// For cross-tenant public channels use a dedicated public tenant.
	AuthorizeChannel func(context.Context, api.Principal, string, string) error
	Redis            redis.UniversalClient
	RedisChannel     string
	// Disk uses a private prefix per tenant, account and logical bucket.
	Disk          storage.Disk
	PublicURL     string
	AuthorizeFile func(ctx context.Context, p api.Principal, action, bucket, key string) error
	// ValidateFile runs before a write. Use it for content validation or
	// anti-malware checks. Direct object store PUT is disabled when present.
	ValidateFile      func(ctx context.Context, key, contentType string, contents []byte) error
	AllowDirectUpload bool
	MaxUploadBytes    int64
	// CDN links may be delegated to a server-owned signer.
	SignDownload func(ctx context.Context, path string, ttl time.Duration) (string, error)
}

// Server holds bounded replay, device, sign-in and upload state. Close the
// server during shutdown to release active streams and abort pending uploads.
type Server struct {
	opts       Options
	ctx        context.Context
	stop       context.CancelFunc
	once       sync.Once
	closeStore func() error
	stream     hub
	files      fileState
}

// New constructs an isolated service instance. No network listener or
// background connection is required unless Redis is configured.
func New(opts Options) (*Server, error) {
	if opts.AccessTTL == 0 {
		opts.AccessTTL = 15 * time.Minute
	}
	if opts.RefreshTTL == 0 {
		opts.RefreshTTL = 30 * 24 * time.Hour
	}
	if opts.AccessTTL <= 0 || opts.RefreshTTL < opts.AccessTTL {
		return nil, errors.New("invalid session lifetime")
	}
	if opts.Disk == nil {
		opts.Disk = storage.NewMemoryDisk()
	}
	if opts.MaxUploadBytes == 0 {
		opts.MaxUploadBytes = 32 << 20
	}
	if opts.MaxUploadBytes < 1 || opts.MaxUploadBytes > 512<<20 {
		return nil, errors.New("max upload must be between 1 byte and 512 MiB")
	}
	opts.PublicURL = strings.TrimRight(opts.PublicURL, "/")
	if opts.PublicURL != "" {
		v, err := url.Parse(opts.PublicURL)
		if err != nil || v.Hostname() == "" || v.User != nil || v.Path != "" || v.RawQuery != "" || v.Fragment != "" || v.Scheme != "https" && !(v.Scheme == "http" && slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, v.Hostname())) {
			return nil, errors.New("public URL must be an HTTPS origin or local development origin")
		}
	}
	if len(opts.Document.Models) > 0 {
		b, err := json.Marshal(opts.Document)
		if err != nil {
			return nil, err
		}
		doc, err := blueprint.Decode(b)
		if err != nil {
			return nil, err
		}
		opts.Document = *doc
	}
	if opts.Redis != nil && opts.RedisChannel == "" {
		return nil, errors.New("supply a Redis channel unique to this application and environment")
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{opts: opts, ctx: ctx, stop: cancel}
	if opts.Sessions == nil {
		s.opts.Sessions = NewMemorySessionStore()
	}
	probe, stop := context.WithTimeout(ctx, 5*time.Second)
	err := s.opts.Sessions.Ping(probe)
	stop()
	if err != nil {
		cancel()
		return nil, errors.New("session store is unavailable or not provisioned")
	}
	s.files.init()
	if err := s.initHub(); err != nil {
		cancel()
		return nil, err
	}
	return s, nil
}

func (s *Server) Close() {
	s.once.Do(func() {
		s.stop()
		s.files.close()
		if s.closeStore != nil {
			_ = s.closeStore()
		}
	})
}

// FromEnv wires a generated app to the original service-token hook. It
// optionally enables one password account for local SDK development.
func FromEnv(doc blueprint.Document, hooks api.Options, configure ...func(*Options) error) (*Server, error) {
	opts := Options{Document: doc, Hooks: hooks, PublicURL: os.Getenv("FOREST_PUBLIC_URL")}
	email, hash := strings.TrimSpace(os.Getenv("FOREST_SDK_EMAIL")), os.Getenv("FOREST_SDK_PASSWORD_HASH")
	if email != "" || hash != "" {
		if strings.EqualFold(os.Getenv("FOREST_ENV"), "production") {
			return nil, errors.New("development account disabled in production")
		}
		if email == "" || !validPasswordHash(hash) {
			return nil, errors.New("set FOREST_SDK_EMAIL and a digest produced by auth.HashPassword in FOREST_SDK_PASSWORD_HASH")
		}
		u := User{Email: email, ID: "development", TenantID: os.Getenv("FOREST_TENANT_ID"), Roles: []string{}}
		for _, v := range strings.Split(os.Getenv("FOREST_SDK_ROLES"), ",") {
			if role := strings.TrimSpace(v); role != "" {
				u.Roles = append(u.Roles, role)
			}
		}
		opts.Password = func(_ context.Context, user, pass string) (User, error) {
			if !auth.VerifyPassword(pass, hash) || !strings.EqualFold(email, user) {
				return User{}, errors.New("invalid credentials")
			}
			return u, nil
		}
	}
	if dir := os.Getenv("FOREST_STORAGE_DIR"); dir != "" {
		d, err := storage.NewLocalDisk(dir)
		if err != nil {
			return nil, fmt.Errorf("open private storage directory: %w", err)
		}
		opts.Disk = d
	}
	backend, err := OpenAuthBackend(doc.Database)
	if err != nil {
		return nil, err
	}
	srv, err := backend.serve(&opts, configure)
	if err != nil {
		_ = backend.Close()
	}
	return srv, err
}

// Register mounts services on a Forest router.
func (s *Server) Register(r *forest.Router) error {
	s.registerAuth(r)
	s.registerStreams(r)
	s.registerFiles(r)
	if s.opts.RegisterRoutes != nil {
		return s.opts.RegisterRoutes(r, s)
	}
	return nil
}

// A stable 52-character alphabetic/numeric identifier across Go versions.
func token() string {
	var raw [32]byte
	rand.Read(raw[:])
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw[:])
}
func isUnavailable(err error) bool {
	var failure *forest.HTTPError
	return errors.As(err, &failure) && failure.Status == 503
}

func (s *Server) require(c *forest.Ctx) (api.Principal, error) {
	c.SetHeader("Cache-Control", "private, no-store")
	p, err := s.Authenticate(c)
	if isUnavailable(err) {
		return api.Principal{}, unavailable()
	}
	if err != nil || p.ID == "" {
		return api.Principal{}, forest.Unauthorized("authenticated session required")
	}
	return p, nil
}

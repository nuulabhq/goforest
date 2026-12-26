package services

import (
	"bytes"
	"context"
	"log/slog"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

// Accounts connects signup and password recovery to an application-owned user
// directory and mailer. Passwords arrive hashed with auth.HashPassword.
// SignUp must create only unverified accounts, with no client-provided roles.
// ForgotPassword must return the zero value for an unknown mailbox. Both
// methods should queue delivery privately and avoid revealing membership via
// timing. Password authentication must enforce verification and account status.
// VerifyEmail and ResetPassword must verify that the account still owns the
// same email address. User IDs must be globally unique across tenants.
type Accounts interface {
	SignUp(ctx context.Context, email, passwordHash, verificationToken string) (User, error)
	VerifyEmail(ctx context.Context, user User) error
	ForgotPassword(ctx context.Context, email, resetToken string) (User, error)
	ResetPassword(ctx context.Context, user User, passwordHash string) error
}

// Challenge namespaces are internal. Provider names are URL path segments.
const verifyPurpose = "/account/verify"
const resetPurpose = "/account/reset"

type registration struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}
type resetRequest struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}
type verification struct {
	Token string `json:"token"`
}

func (s *Server) registerAccounts(r *forest.Router) {
	r.POST("/sign-up", forest.StrictJSON(s.register))
	r.POST("/verify-email", forest.StrictJSON(s.verifyMailbox))
	r.POST("/forgot-password", forest.StrictJSON(s.forgot))
	r.POST("/reset-password", forest.StrictJSON(s.reset))
}
func address(raw string) (string, error) {
	email := strings.TrimSpace(raw)
	parsed, err := mail.ParseAddress(email)
	if err != nil || len(email) > 254 || parsed.Address != email {
		return "", forest.BadRequest("invalid email address")
	}
	return email, nil
}
func (s *Server) passwordHash(password string) (string, error) {
	if size := utf8.RuneCountInString(password); size < 15 || size > 1024 {
		return "", forest.BadRequest("password requires 15 to 1024 characters")
	}
	if s.opts.ValidatePassword != nil && s.opts.ValidatePassword(password) != nil {
		return "", forest.BadRequest("password rejected by policy")
	}
	encoded, err := auth.HashPassword(password)
	if err != nil {
		return "", forest.InternalServerError("cannot prepare credentials")
	}
	return encoded, nil
}

func (s *Server) register(c *forest.Ctx, r registration) (map[string]bool, error) {
	email, err := address(r.Email)
	if err != nil {
		return nil, err
	}
	encoded, err := s.passwordHash(r.Password)
	if err != nil {
		return nil, err
	}
	return s.deliver(c, verifyPurpose, email, encoded)
}
func (s *Server) forgot(c *forest.Ctx, r magicRequest) (map[string]bool, error) {
	email, err := address(r.Email)
	if err != nil {
		return nil, err
	}
	return s.deliver(c, resetPurpose, email, "")
}
func (s *Server) deliver(c *forest.Ctx, purpose, email, encoded string) (map[string]bool, error) {
	// Apply the same budget before looking up known and unknown mailboxes.
	// Throttling one purpose must not prevent password recovery via another.
	allowed, err := s.allowAuth(c.Context(), "mail:"+purpose+":"+mailboxDigest(email), 4, time.Minute)
	if err != nil {
		return nil, err
	}
	if !allowed {
		c.SetHeader("Retry-After", "60")
		return nil, forest.TooManyRequests("slow down email requests")
	}
	marker, err := s.resetMarker(c.Context(), email)
	if err != nil {
		return nil, err
	}
	token := token()
	var u User
	switch purpose {
	case verifyPurpose:
		u, err = s.opts.Accounts.SignUp(c.Context(), email, encoded, token)
	case resetPurpose:
		u, err = s.opts.Accounts.ForgotPassword(c.Context(), email, token)
	default:
		u, err = s.opts.SendMagic(c.Context(), email, token)
	}
	if err != nil {
		// Directory errors may contain addresses, provider responses or secrets.
		slog.Warn("account challenge unavailable", "purpose", purpose)
	} else if u.ID != "" {
		ctx := c.Context()
		for attempt := 0; attempt < 16; attempt++ {
			a, raw, err := s.account(ctx, accountKey(u.ID))
			if err != nil {
				return nil, err
			}
			current, err := s.resetMarker(ctx, email)
			if err != nil {
				return nil, err
			}
			if time.Now().Before(a.ResetUntil) || !bytes.Equal(marker, current) {
				break
			}
			// A link created just before its generation record expires must still
			// be verifiable for the entire challenge window.
			if a.Generation != "" {
				ok, err := s.save(ctx, accountKey(u.ID), raw, a)
				if err != nil {
					return nil, err
				}
				if !ok {
					if attempt == 15 {
						return nil, unavailable()
					}
					continue
				}
			}
			if err := s.reserve(ctx, purpose, token, challenge{User: u, Generation: a.Generation, Mailbox: email}); err != nil {
				return nil, err
			}
			break
		}
	}
	return map[string]bool{"sent": true}, nil
}

func (s *Server) verifyMailbox(c *forest.Ctx, r verification) (map[string]bool, error) {
	ch, ok, err := s.consume(c.Context(), r.Token, verifyPurpose)
	if err != nil {
		return nil, err
	}
	if !ok || ch.User.ID == "" || s.opts.Accounts.VerifyEmail(c.Context(), ch.User) != nil {
		return nil, forest.BadRequest("invalid or expired verification link")
	}
	return map[string]bool{"verified": true}, nil
}

func (s *Server) reset(c *forest.Ctx, r resetRequest) (map[string]bool, error) {
	ctx := c.Context()
	ch, ok, err := s.consume(ctx, r.Token, resetPurpose)
	if err != nil {
		return nil, err
	}
	invalid := forest.BadRequest("invalid or expired password link")
	if !ok || ch.User.ID == "" {
		return nil, invalid
	}
	encoded, err := s.passwordHash(r.Password)
	if err != nil {
		return nil, err
	}
	key := accountKey(ch.User.ID)
	// Invalidate every device and prior link before modifying the external
	// directory. The bounded fence fails closed even if this worker dies.
	generation := token()
	for range 16 {
		a, raw, err := s.account(ctx, key)
		if err != nil {
			return nil, err
		}
		if a.Generation != ch.Generation || time.Now().Before(a.ResetUntil) {
			return nil, invalid
		}
		a.Devices = map[string]device{}
		a.ResetUntil = time.Now().Add(5 * time.Minute)
		a.Generation = generation
		changed, err := s.save(ctx, key, raw, a)
		if err != nil {
			return nil, err
		}
		if !changed {
			continue
		}
		if err := s.changeMarker(ctx, ch.Mailbox); err != nil {
			return nil, err
		}
		updateCtx, stop := context.WithTimeout(ctx, time.Minute)
		defer stop()
		changeErr := s.opts.Accounts.ResetPassword(updateCtx, ch.User, encoded)
		after, revision, err := s.account(ctx, key)
		if err != nil {
			return nil, err
		}
		if after.Generation != generation {
			return nil, invalid
		}
		after.ResetUntil = time.Time{}
		if err := s.changeMarker(ctx, ch.Mailbox); err != nil {
			return nil, err
		}
		cleared, err := s.save(ctx, key, revision, after)
		if err != nil || !cleared {
			return nil, unavailable()
		}
		if changeErr != nil {
			return nil, forest.BadRequest("password update failed")
		}
		return map[string]bool{"reset": true}, nil
	}
	return nil, unavailable()
}

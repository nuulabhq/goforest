package services

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"slices"
	"strings"
	"time"

	forest "github.com/nuulabhq/goforest"
)

// All devices of one account share a single compare-and-swap boundary. No
// scan or distributed lock is needed to revoke every device on reset. A
// random device locator is never reused and contains only the record key.
type device struct {
	User                            User
	Name                            string
	Created, Expires, RefreshExpiry time.Time
	Access, Refresh                 string
}
type accountSessions struct {
	Generation string
	ResetUntil time.Time
	Devices    map[string]device
}

func accountKey(id string) string { return "acct:" + fingerprint(id) }
func (s *Server) account(ctx context.Context, key string) (accountSessions, []byte, error) {
	raw, err := s.opts.Sessions.Get(ctx, key)
	if err != nil {
		return accountSessions{}, nil, unavailable()
	}
	a := accountSessions{Devices: map[string]device{}}
	if raw != nil && (json.Unmarshal(raw, &a) != nil || a.Devices == nil) {
		return accountSessions{}, nil, unavailable()
	}
	for k, d := range a.Devices {
		if !time.Now().Before(d.RefreshExpiry) {
			delete(a.Devices, k)
		}
	}
	return a, raw, nil
}

func (s *Server) save(ctx context.Context, key string, old []byte, a accountSessions) (bool, error) {
	// Preserve a reset generation until all prior one-use codes have expired.
	until := time.Now().Add(10 * time.Minute)
	for _, d := range a.Devices {
		if d.RefreshExpiry.After(until) {
			until = d.RefreshExpiry
		}
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return false, unavailable()
	}
	ok, err := s.opts.Sessions.CompareAndSwap(ctx, key, old, raw, time.Until(until))
	if err != nil {
		return false, unavailable()
	}
	return ok, nil
}

func (s *Server) locate(ctx context.Context, bearer, prefix string) (string, string, error) {
	if !strings.HasPrefix(bearer, prefix) {
		return "", "", nil
	}
	id, proof, ok := strings.Cut(strings.TrimPrefix(bearer, prefix), ".")
	if !ok || len(id) != 52 || len(proof) != 52 {
		return "", "", nil
	}
	raw, err := s.opts.Sessions.Get(ctx, "loc:"+fingerprint(id))
	if err != nil {
		return "", "", unavailable()
	}
	if raw == nil {
		return "", "", nil
	}
	if len(raw) != 69 || !bytes.HasPrefix(raw, []byte("acct:")) {
		return "", "", unavailable()
	}
	return id, string(raw), nil
}

func matches(secret, encoded string) bool {
	return subtle.ConstantTimeCompare([]byte(fingerprint(secret)), []byte(encoded)) == 1
}
func (s *Server) lookup(c *forest.Ctx) (string, User, error) {
	bearer := c.BearerToken()
	id, key, err := s.locate(c.Context(), bearer, "fs_")
	if err != nil || id == "" {
		return "", User{}, err
	}
	return s.lookupDevice(c.Context(), id, key, bearer)
}

func (s *Server) lookupDevice(ctx context.Context, id, key, bearer string) (string, User, error) {
	a, _, err := s.account(ctx, key)
	if err != nil {
		return "", User{}, err
	}
	d, ok := a.Devices[id]
	if !ok || !time.Now().Before(d.Expires) || !matches(bearer, d.Access) {
		return "", User{}, nil
	}
	return id, d.User, nil
}

func (s *Server) devices(c *forest.Ctx) error {
	id, u, err := s.lookup(c)
	if err != nil {
		return err
	}
	if id == "" {
		return forest.Unauthorized("session required")
	}
	a, _, err := s.account(c.Context(), accountKey(u.ID))
	if err != nil {
		return err
	}
	if !matches(c.BearerToken(), a.Devices[id].Access) {
		return forest.Unauthorized("session required")
	}
	result := []map[string]any{}
	for key, d := range a.Devices {
		if d.User.ID == u.ID && d.User.TenantID == u.TenantID {
			result = append(result, map[string]any{"id": key, "device": d.Name, "created_at": d.Created.Unix(), "current": id == key})
		}
	}
	return c.OK(result)
}
func (s *Server) revokeDevice(c *forest.Ctx) error {
	id, key, err := s.locate(c.Context(), c.BearerToken(), "fs_")
	if err != nil {
		return err
	}
	if id == "" {
		return forest.Unauthorized("session required")
	}
	target := c.Param("id")
	for range 16 {
		a, raw, err := s.account(c.Context(), key)
		if err != nil {
			return err
		}
		actor := a.Devices[id]
		if !time.Now().Before(actor.Expires) || !matches(c.BearerToken(), actor.Access) {
			return forest.Unauthorized("session required")
		}
		d, ok := a.Devices[target]
		if !ok || d.User.ID != actor.User.ID || d.User.TenantID != actor.User.TenantID {
			return c.NoContent()
		}
		delete(a.Devices, target)
		changed, err := s.save(c.Context(), key, raw, a)
		if err != nil {
			return err
		}
		if changed {
			return c.NoContent()
		}
	}
	return unavailable()
}

func (s *Server) tokens(id string, d *device) Session {
	access := "fs_" + id + "." + token()
	refresh := "fr_" + id + "." + token()
	d.Expires = time.Now().Add(s.opts.AccessTTL)
	if d.Expires.After(d.RefreshExpiry) {
		d.Expires = d.RefreshExpiry
	}
	d.Access = fingerprint(access)
	d.Refresh = fingerprint(refresh)
	return Session{AccessToken: access, RefreshToken: refresh, ExpiresAt: d.Expires.Unix(), User: d.User}
}

// Read the reset marker before calling an external account directory. It is
// checked again after loading the account's CAS revision, closing the window
// where an old password could finish authenticating after a concurrent reset.
// Keep unrelated accounts independent during password recovery. Only a
// digest of the normalized login address is used in the storage key.
func mailboxDigest(email string) string {
	return fingerprint(strings.ToLower(strings.TrimSpace(email)))
}
func markerKey(email string) string { return "password-reset:" + mailboxDigest(email) }
func (s *Server) resetMarker(ctx context.Context, email string) ([]byte, error) {
	raw, err := s.opts.Sessions.Get(ctx, markerKey(email))
	if err != nil {
		return nil, unavailable()
	}
	return raw, nil
}
func (s *Server) changeMarker(ctx context.Context, email string) error {
	for range 16 {
		raw, err := s.resetMarker(ctx, email)
		if err != nil {
			return err
		}
		changed, err := s.opts.Sessions.CompareAndSwap(ctx, markerKey(email), raw, []byte(token()), 24*time.Hour)
		if err != nil {
			return unavailable()
		}
		if changed {
			return nil
		}
	}
	return unavailable()
}

type loginGuard struct {
	email      string
	marker     []byte
	generation *string
}

func (s *Server) issue(c *forest.Ctx, u User, factor string, guard loginGuard) (Session, error) {
	if strings.TrimSpace(u.ID) == "" {
		return denied()
	}
	u.Roles = append([]string{}, u.Roles...)
	ctx := c.Context()
	if s.opts.CheckFactor != nil && s.opts.CheckFactor(ctx, u, factor) != nil {
		return denied()
	}
	now := time.Now()
	d := device{User: u, Name: c.Header("User-Agent"), Created: now, RefreshExpiry: now.Add(s.opts.RefreshTTL)}
	if len(d.Name) > 256 {
		d.Name = d.Name[:256]
	}
	id, key := token(), accountKey(u.ID)
	sess := s.tokens(id, &d)
	located := false
	for range 16 {
		a, old, err := s.account(ctx, key)
		if err != nil {
			return Session{}, err
		}
		if time.Now().Before(a.ResetUntil) || guard.generation != nil && a.Generation != *guard.generation {
			return denied()
		}
		if guard.email != "" {
			current, err := s.resetMarker(ctx, guard.email)
			if err != nil {
				return Session{}, err
			}
			if !bytes.Equal(current, guard.marker) {
				return denied()
			}
		}
		if len(a.Devices) >= 64 {
			return Session{}, forest.TooManyRequests("remove a device before signing in again")
		}
		if !located {
			ok, err := s.opts.Sessions.CompareAndSwap(ctx, "loc:"+fingerprint(id), nil, []byte(key), time.Until(d.RefreshExpiry))
			if err != nil || !ok {
				return Session{}, unavailable()
			}
			located = true
		}
		a.Devices[id] = d
		ok, err := s.save(ctx, key, old, a)
		if err != nil {
			return Session{}, err
		}
		if ok {
			return sess, nil
		}
	}
	return Session{}, unavailable()
}

func (s *Server) signOut(c *forest.Ctx, r refreshRequest) (map[string]bool, error) {
	_, _, err := s.exchange(c.Context(), r.RefreshToken, "", true)
	return map[string]bool{"signed_out": true}, err
}
func (s *Server) rotate(c *forest.Ctx, refresh, tenant string) (Session, error) {
	out, valid, err := s.exchange(c.Context(), refresh, tenant, false)
	if err != nil {
		return Session{}, err
	}
	if !valid {
		return denied()
	}
	return out, nil
}

func (s *Server) exchange(ctx context.Context, refresh, tenant string, logout bool) (Session, bool, error) {
	id, key, err := s.locate(ctx, refresh, "fr_")
	if err != nil || id == "" {
		return Session{}, false, err
	}
	spent := "used:" + fingerprint(refresh)
	var resolved *User
	for range 16 {
		a, raw, err := s.account(ctx, key)
		if err != nil {
			return Session{}, false, err
		}
		d, ok := a.Devices[id]
		if !ok {
			return Session{}, false, nil
		}
		if !matches(refresh, d.Refresh) {
			// A random incorrect proof must never be enough to revoke a device.
			marker, err := s.opts.Sessions.Get(ctx, spent)
			if err != nil {
				return Session{}, false, unavailable()
			}
			if string(marker) != id {
				return Session{}, false, nil
			}
			logout = true
		}
		var out Session
		if logout {
			delete(a.Devices, id)
		} else {
			if resolved == nil {
				user := d.User
				user.Roles = slices.Clone(user.Roles)
				if s.opts.Resolve != nil {
					if tenant == "" {
						tenant = user.TenantID
					}
					next, err := s.opts.Resolve(ctx, user, tenant)
					if err != nil || next.ID != user.ID || next.TenantID != tenant {
						return Session{}, false, nil
					}
					next.Roles = append([]string{}, next.Roles...)
					user = next
				}
				resolved = &user
			}
			if !time.Now().Before(d.RefreshExpiry) {
				return Session{}, false, nil
			}
			// Persist the replay marker before publishing the replacement. The
			// account CAS is the sole commit point, including on concurrent requests.
			if _, err := s.opts.Sessions.CompareAndSwap(ctx, spent, nil, []byte(id), time.Until(d.RefreshExpiry)); err != nil {
				return Session{}, false, unavailable()
			}
			d.User = *resolved
			out = s.tokens(id, &d)
			a.Devices[id] = d
		}
		ok, err = s.save(ctx, key, raw, a)
		if err != nil {
			return Session{}, false, err
		}
		if ok {
			return out, !logout, nil
		}
	}
	return Session{}, false, unavailable()
}

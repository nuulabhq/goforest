package connect_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/connect"
)

func TestConnect_LifecycleTokensLinksAndTriggers(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "connect.json")
	mgr := connect.NewManager(storePath)

	if len(mgr.Discover("git")) == 0 {
		t.Fatal("expected github in Discover('git')")
	}

	conn, err := mgr.CreateConnector("github", "acme-gh", connect.AuthOAuth2, "repo")
	if err != nil {
		t.Fatalf("CreateConnector failed: %v", err)
	}

	// Install an expired token to verify automatic TokenRefresher flow
	err = mgr.Install(conn.Ref(), connect.Installation{
		Subject:      connect.Subject{Type: "app"},
		AccessToken:  "old-token",
		RefreshToken: "refresh-xyz",
		ExpiresAt:    time.Now().Add(-1 * time.Minute),
	})
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}

	mgr.SetTokenRefresher(func(ctx context.Context, c *connect.Connector, inst *connect.Installation) (*connect.Installation, error) {
		inst.AccessToken = "fresh-token"
		inst.ExpiresAt = time.Now().Add(15 * time.Minute)
		return inst, nil
	})

	// Unattached project must be rejected
	if _, err := mgr.GetToken(context.Background(), conn.Ref(), connect.TokenRequest{
		Subject:     connect.Subject{Type: "app"},
		ProjectID:   "proj-1",
		Environment: "production",
	}); err == nil {
		t.Fatal("expected GetToken to fail before ProjectLink Attach")
	}

	if err := mgr.Attach(conn.Ref(), "proj-1", "production"); err != nil {
		t.Fatal(err)
	}

	tok, err := mgr.GetToken(context.Background(), conn.Ref(), connect.TokenRequest{
		Subject:     connect.Subject{Type: "app"},
		ProjectID:   "proj-1",
		Environment: "production",
	})
	if err != nil {
		t.Fatalf("GetToken failed: %v", err)
	}
	if tok.Token != "fresh-token" {
		t.Fatalf("expected refreshed token 'fresh-token', got %q", tok.Token)
	}

	// Register trigger and verify HMAC signature validation + max-3 enforcement
	var received []byte
	mgr.SetTriggerHandler(func(ctx context.Context, trig connect.Trigger, payload []byte) error {
		received = payload
		return nil
	})

	secret := "whsec_test"
	for i := 0; i < 3; i++ {
		if _, err := mgr.RegisterTrigger(conn.Ref(), connect.Trigger{
			Event:         "push",
			Environment:   "production",
			Path:          "/api/hooks/github",
			SigningSecret: secret,
		}); err != nil {
			t.Fatalf("RegisterTrigger %d failed: %v", i, err)
		}
	}
	if _, err := mgr.RegisterTrigger(conn.Ref(), connect.Trigger{Event: "push"}); err == nil {
		t.Fatal("expected error when exceeding 3 triggers per connector")
	}

	body := []byte(`{"ref":"refs/heads/main"}`)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	if _, err := mgr.VerifyAndDispatchTrigger(context.Background(), conn.Ref(), "push", "sha256=bad", body); err == nil {
		t.Fatal("expected invalid signature to be rejected")
	}

	count, err := mgr.VerifyAndDispatchTrigger(context.Background(), conn.Ref(), "push", sig, body)
	if err != nil || count != 3 || string(received) != string(body) {
		t.Fatalf("unexpected trigger dispatch result: count=%d err=%v body=%q", count, err, string(received))
	}

	// Reload from disk to verify persistence
	mgr2 := connect.NewManager(storePath)
	if _, ok := mgr2.GetConnector("github/acme-gh"); !ok {
		t.Fatal("expected connector persisted to disk")
	}

	// Verify TokenSource and inspection helpers
	src := mgr2.TokenSource("github/acme-gh", connect.TokenRequest{
		Subject:     connect.Subject{Type: "app"},
		ProjectID:   "proj-1",
		Environment: "production",
	})
	tokVal, err := src(context.Background())
	if err != nil || tokVal != "fresh-token" {
		t.Fatalf("expected TokenSource to return fresh-token, got %q err=%v", tokVal, err)
	}
	if len(mgr2.ListLinks("github/acme-gh")) != 1 || len(mgr2.ListTriggers("github/acme-gh")) != 3 {
		t.Fatalf("unexpected links/triggers counts")
	}
	insts := mgr2.ListInstallations("github/acme-gh")
	if len(insts) != 1 || insts[0].AccessToken != "" {
		t.Fatalf("expected redacted installation summary, got %+v", insts)
	}
}

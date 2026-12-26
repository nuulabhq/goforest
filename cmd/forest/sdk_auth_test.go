package main

import (
	"bytes"
	"encoding/base64"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/api"
	"github.com/nuulabhq/goforest/blueprint/services"
)

func TestSDKAuthProvision(t *testing.T) {
	const providerKey = "re_example_sender_secret"
	var secret string
	run := func(wantOK bool, args ...string) string {
		t.Helper()
		c := newSDKCmd()
		var out bytes.Buffer
		c.SetOut(&out)
		c.SetErr(&out)
		c.SetArgs(append([]string{"auth"}, args...))
		err := c.ExecuteContext(t.Context())
		if strings.Contains(out.String(), providerKey) || secret != "" && strings.Contains(out.String(), secret) {
			t.Fatal("credential in CLI output")
		}
		if wantOK != (err == nil) {
			t.Fatalf("unexpected outcome for %s: %v", args, err)
		}
		return strings.TrimSpace(out.String())
	}
	secret = run(true, "mail-key")
	if raw, err := base64.StdEncoding.DecodeString(secret); err != nil || len(raw) != 32 {
		t.Fatal("expected 32-byte queue key")
	}
	for k, v := range map[string]string{
		"FOREST_ENV": "production", "FOREST_SDK_SERVICES": "1", "FOREST_SDK_ACCOUNTS": "sql", "FOREST_SESSION_DRIVER": "sql",
		"FOREST_SESSION_NAMESPACE": "test", "FOREST_SDK_PASSWORD_HASH": "", "FOREST_SDK_EMAIL": "", "FOREST_STORAGE_DIR": "",
		"FOREST_SESSION_DATABASE": "", "FOREST_SESSION_DATABASE_URL": "", "FOREST_ACCOUNT_DATABASE": "", "FOREST_ACCOUNT_DATABASE_URL": "",
		"DATABASE_URL": filepath.Join(t.TempDir(), "auth.sqlite"), "FOREST_MAIL_PROVIDER": "resend", "FOREST_MAIL_TIMEOUT": "10s",
		"FOREST_MAIL_FROM": "Example <sender@example.org>", "RESEND_API_KEY": providerKey, "FOREST_ACCOUNT_MAIL_KEY": secret,
	} {
		t.Setenv(k, v)
	}
	run(false, "check", "--database", "sqlite")
	run(true, "migrate", "--database", "sqlite")
	run(true, "migrate", "--database", "sqlite")
	run(true, "check", "--database", "sqlite")
	run(true, "cleanup", "--database", "sqlite", "--limit", "10")
	run(false, "cleanup", "--database", "sqlite", "--limit", "0")

	open := func() error {
		s, err := services.FromEnv(blueprint.Document{Database: "sqlite"}, api.Options{})
		if err == nil {
			s.Close()
		}
		return err
	}
	if err := open(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FOREST_ACCOUNT_MAIL_KEY", "bad-key")
	run(false, "check", "--database", "sqlite")
	t.Setenv("FOREST_ACCOUNT_MAIL_KEY", secret)
	t.Setenv("FOREST_SDK_EMAIL", "sample@example.org")
	if open() == nil {
		t.Fatal("production accepted the development account")
	}
	t.Setenv("FOREST_SDK_EMAIL", "")
	t.Setenv("FOREST_SDK_ACCOUNTS", "")
	t.Setenv("FOREST_SESSION_DRIVER", "memory")
	if open() == nil {
		t.Fatal("production accepted a process-local session store")
	}
}

package connect_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/connect"
)

func TestEmptyListsMarshalAsArrays(t *testing.T) {
	m := connect.NewManager()
	m.CreateConnector("github", "gh", connect.AuthOAuth2)
	cases := map[string]any{
		"discover":      m.Discover("no-such-provider-xyz"),
		"links":         m.ListLinks("github/gh"),
		"triggers":      m.ListTriggers("github/gh"),
		"installations": m.ListInstallations("github/gh"),
		"links-unknown": m.ListLinks("nope"),
		"connectors":    connect.NewManager().ListConnectors(),
	}
	for name, v := range cases {
		b, _ := json.Marshal(v)
		if string(b) != "[]" {
			t.Errorf("%s marshals to %s, want []", name, b)
		}
	}
}

func TestResolveRefForms(t *testing.T) {
	m := connect.NewManager()
	c, _ := m.CreateConnector("GitHub", "acme", connect.AuthOAuth2)
	for _, ref := range []string{"github/acme", "GitHub/acme", c.ID, "acme", " acme "} {
		got, err := m.ResolveRef(ref)
		if err != nil || got != "github/acme" {
			t.Errorf("ResolveRef(%q) = %q, %v", ref, got, err)
		}
	}
	if _, err := m.ResolveRef("missing"); !errors.Is(err, connect.ErrNotFound) {
		t.Fatalf("err=%v", err)
	}
	m.CreateConnector("slack", "acme", connect.AuthOAuth2)
	if _, err := m.ResolveRef("acme"); !errors.Is(err, connect.ErrAmbiguousRef) {
		t.Fatalf("bare ambiguous name: err=%v", err)
	}
	if got, _ := m.ResolveRef("slack/acme"); got != "slack/acme" {
		t.Fatalf("got %q", got)
	}
}

func TestResolverUsedByAllOperations(t *testing.T) {
	m := connect.NewManager()
	c, _ := m.CreateConnector("github", "acme", connect.AuthOAuth2, "repo")
	if err := m.Install(c.ID, connect.Installation{Subject: connect.Subject{Type: "app"}, AccessToken: "tok"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Attach("acme", "p1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RegisterTrigger("acme", connect.Trigger{Event: "push"}); err != nil {
		t.Fatal(err)
	}
	tok, err := m.GetToken(context.Background(), "acme", connect.TokenRequest{Subject: connect.Subject{Type: "app"}, ProjectID: "p1"})
	if err != nil || tok.Token != "tok" || tok.Connector != "github/acme" {
		t.Fatalf("tok=%+v err=%v", tok, err)
	}
	if n := len(m.ListLinks(c.ID)); n != 1 {
		t.Fatalf("links by id=%d", n)
	}
	if n, err := m.VerifyAndDispatchTrigger(context.Background(), "acme", "push", "", nil); err != nil || n != 1 {
		t.Fatalf("dispatch n=%d err=%v", n, err)
	}
	if err := m.Detach("acme", "p1", ""); err != nil || len(m.ListLinks("acme")) != 0 {
		t.Fatalf("detach err=%v", err)
	}
	// DELETE by bare name and by ID both work now.
	if err := m.DeleteConnector("acme"); err != nil {
		t.Fatal(err)
	}
	c2, _ := m.CreateConnector("github", "other", connect.AuthOAuth2)
	if err := m.DeleteConnector(c2.ID); err != nil {
		t.Fatal(err)
	}
	if len(m.ListConnectors()) != 0 || len(m.ListInstallations("")) != 0 {
		t.Fatal("connectors not deleted")
	}
}

func TestConnectorJSONHasRef(t *testing.T) {
	m := connect.NewManager()
	c, _ := m.CreateConnector("github", "acme", connect.AuthOAuth2)
	b, _ := json.Marshal(c)
	var got map[string]any
	json.Unmarshal(b, &got)
	if got["ref"] != "github/acme" || got["id"] != c.ID {
		t.Fatalf("json=%s", b)
	}
	// Round-trip ignores ref.
	var back connect.Connector
	if err := json.Unmarshal(b, &back); err != nil || back.Ref() != "github/acme" {
		t.Fatalf("round trip: %+v %v", back, err)
	}
}

func TestInstallationExpiresAtAndTokenType(t *testing.T) {
	m := connect.NewManager()
	m.CreateConnector("stripe", "s", connect.AuthAPIKey)
	exp := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := m.Install("stripe/s", connect.Installation{
		Subject: connect.Subject{Type: "app"}, AccessToken: "k", TokenType: "Basic", ExpiresAt: exp,
	}); err != nil {
		t.Fatal(err)
	}
	tok, err := m.GetToken(context.Background(), "stripe/s", connect.TokenRequest{Subject: connect.Subject{Type: "app"}})
	if err != nil || tok.TokenType != "Basic" || !tok.ExpiresAt.Equal(exp) {
		t.Fatalf("tok=%+v err=%v", tok, err)
	}
	insts := m.ListInstallations("stripe/s")
	if len(insts) != 1 || insts[0].AccessToken != "" || insts[0].TokenType != "Basic" || !insts[0].ExpiresAt.Equal(exp) {
		t.Fatalf("insts=%+v", insts)
	}
	// A zero ExpiresAt is omitted from JSON.
	b, _ := json.Marshal(connect.Installation{ID: "x"})
	if strings.Contains(string(b), "expires_at") {
		t.Fatalf("zero expires_at serialized: %s", b)
	}
}

func TestListWithoutFilterReturnsAll(t *testing.T) {
	m := connect.NewManager()
	m.CreateConnector("github", "a", connect.AuthOAuth2)
	m.CreateConnector("slack", "b", connect.AuthOAuth2)
	m.Install("github/a", connect.Installation{Subject: connect.Subject{Type: "app"}, AccessToken: "1"})
	m.Install("slack/b", connect.Installation{Subject: connect.Subject{Type: "user", ID: "u"}, AccessToken: "2"})
	m.Attach("github/a", "p", "production")
	m.Attach("slack/b", "p", "preview")
	m.RegisterTrigger("github/a", connect.Trigger{Event: "push"})
	m.RegisterTrigger("slack/b", connect.Trigger{Event: "message"})

	if n := len(m.ListInstallations("")); n != 2 {
		t.Fatalf("installations=%d", n)
	}
	if n := len(m.ListLinks("")); n != 2 {
		t.Fatalf("links=%d", n)
	}
	if n := len(m.ListTriggers("")); n != 2 {
		t.Fatalf("triggers=%d", n)
	}
	for _, inst := range m.ListInstallations("") {
		if inst.AccessToken != "" {
			t.Fatal("token leaked")
		}
	}
}

func TestTriggerRedacted(t *testing.T) {
	m := connect.NewManager()
	m.CreateConnector("github", "a", connect.AuthOAuth2)
	m.RegisterTrigger("github/a", connect.Trigger{Event: "push", SigningSecret: "shh"})
	m.RegisterTrigger("github/a", connect.Trigger{Event: "pr"})
	red := m.ListTriggersRedacted("")
	b, _ := json.Marshal(red)
	if strings.Contains(string(b), "shh") || strings.Contains(string(b), `"signing_secret":`) {
		t.Fatalf("secret leaked: %s", b)
	}
	if !red[0].HasSigningSecret || red[1].HasSigningSecret {
		t.Fatalf("redacted=%+v", red)
	}
	// The stored trigger still verifies signatures.
	if _, err := m.VerifyAndDispatchTrigger(context.Background(), "github/a", "push", "sha256=bad", []byte("x")); err == nil {
		t.Fatal("expected signature failure")
	}
}

func TestDispatchTriggerEnvironmentFilter(t *testing.T) {
	m := connect.NewManager()
	m.CreateConnector("github", "a", connect.AuthOAuth2)
	m.RegisterTrigger("github/a", connect.Trigger{Event: "push", Environment: "production", Path: "/hooks/prod"})
	m.RegisterTrigger("github/a", connect.Trigger{Event: "push", Environment: "preview", Path: "/hooks/preview"})
	m.RegisterTrigger("github/a", connect.Trigger{Event: "*", Path: "/hooks/all"})

	var mu sync.Mutex
	var paths []string
	m.SetTriggerHandler(func(ctx context.Context, tr connect.Trigger, payload []byte) error {
		mu.Lock()
		paths = append(paths, tr.Path)
		mu.Unlock()
		return nil
	})
	n, err := m.DispatchTrigger(context.Background(), connect.TriggerEvent{ConnectorRef: "a", Event: "push", Environment: "preview"})
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if strings.Join(paths, ",") != "/hooks/preview,/hooks/all" {
		t.Fatalf("paths=%v", paths)
	}
	paths = nil
	if n, _ := m.VerifyAndDispatchTrigger(context.Background(), "github/a", "push", "", nil); n != 3 {
		t.Fatalf("no env filter: n=%d", n)
	}
}

func TestTeamID(t *testing.T) {
	m := connect.NewManager()
	m.CreateConnector("github", "a", connect.AuthOAuth2)
	m.CreateConnector("github", "b", connect.AuthOAuth2)
	if err := m.SetConnectorTeam("a", "team-1"); err != nil {
		t.Fatal(err)
	}
	got := m.ListConnectorsByTeam("team-1")
	if len(got) != 1 || got[0].Name != "a" || got[0].TeamID != "team-1" {
		t.Fatalf("got=%+v", got)
	}
}

func TestStoreSharedBetweenManagers(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".forest", "connect.json")
	server := connect.NewManager(path)
	cli := connect.NewManager(path) // loaded before server writes anything

	if _, err := server.CreateConnector("github", "from-server", connect.AuthOAuth2); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.CreateConnector("slack", "from-cli", connect.AuthOAuth2); err != nil {
		t.Fatal(err)
	}
	// Neither write clobbered the other.
	for _, m := range []*connect.Manager{server, cli, connect.NewManager(path)} {
		if n := len(m.ListConnectors()); n != 2 {
			t.Fatalf("manager sees %d connectors, want 2", n)
		}
	}
	if err := server.Install("from-cli", connect.Installation{Subject: connect.Subject{Type: "app"}, AccessToken: "t"}); err != nil {
		t.Fatal(err)
	}
	tok, err := cli.GetToken(context.Background(), "slack/from-cli", connect.TokenRequest{})
	if err != nil || tok.Token != "t" {
		t.Fatalf("cli does not see server install: %+v %v", tok, err)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode=%v", st.Mode())
	}
	if matches, _ := filepath.Glob(path + ".tmp-*"); len(matches) != 0 {
		t.Fatalf("temp files left: %v", matches)
	}
}

func TestStoreConcurrentWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connect.json")
	a, b := connect.NewManager(path), connect.NewManager(path)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			if _, err := a.CreateConnector("github", "a"+string(rune('0'+i)), connect.AuthOAuth2); err != nil {
				t.Error(err)
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			if _, err := b.CreateConnector("slack", "b"+string(rune('0'+i)), connect.AuthOAuth2); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if n := len(connect.NewManager(path).ListConnectors()); n != 20 {
		t.Fatalf("lost writes: %d connectors, want 20", n)
	}
}

func TestCorruptStoreIsNotOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connect.json")
	os.WriteFile(path, []byte("{not json"), 0o600)
	m := connect.NewManager(path)
	if m.LoadError() == nil {
		t.Fatal("expected LoadError for corrupt store")
	}
	if _, err := m.CreateConnector("github", "x", connect.AuthOAuth2); err == nil {
		t.Fatal("expected write to corrupt store to fail")
	}
	data, _ := os.ReadFile(path)
	if string(data) != "{not json" {
		t.Fatalf("corrupt store was overwritten: %q", data)
	}
}

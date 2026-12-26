package identity

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
	"github.com/go-webauthn/webauthn/protocol/webauthncose"
	"github.com/go-webauthn/webauthn/webauthn"
	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint/dbconn"
	"github.com/nuulabhq/goforest/blueprint/services"
)

type testPasskeyChallenge struct {
	ID        string `json:"id"`
	Challenge struct {
		PublicKey struct {
			Challenge              string                          `json:"challenge"`
			UserVerification       string                          `json:"userVerification"`
			AuthenticatorSelection protocol.AuthenticatorSelection `json:"authenticatorSelection"`
		} `json:"publicKey"`
	} `json:"challenge"`
}

func passkeyJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func passkeyCBOR(t *testing.T, v any) []byte {
	t.Helper()
	data, err := webauthncbor.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Construct the wire payloads a local authenticator would return. The standard
// library signs each assertion with an ephemeral key. Production verification
// runs through go-webauthn for every positive and negative case.
func passkeyAnswer(t *testing.T, key ed25519.PrivateKey, id, handle []byte, c testPasskeyChallenge, origin string, uv bool, count uint32) map[string]any {
	t.Helper()
	create := count == 0
	flags := protocol.FlagUserPresent
	if uv {
		flags |= protocol.FlagUserVerified
	}
	kind := "webauthn.get"
	if create {
		kind = "webauthn.create"
		flags |= protocol.FlagAttestedCredentialData
	}
	b64 := base64.RawURLEncoding.EncodeToString
	data := passkeyJSON(t, map[string]any{"type": kind, "challenge": c.Challenge.PublicKey.Challenge, "origin": origin, "crossOrigin": false})
	response := map[string]any{"clientDataJSON": b64(data)}
	rpid := sha256.Sum256([]byte("forest.example"))
	authData := append(rpid[:], byte(flags))
	authData = binary.BigEndian.AppendUint32(authData, count)
	if create {
		// The registration buffer contains AAGUID, credential ID and COSE key.
		authData = append(authData, make([]byte, 16)...)
		authData = binary.BigEndian.AppendUint16(authData, uint16(len(id)))
		authData = append(authData, id...)
		authData = append(authData, passkeyCBOR(t, map[int]any{
			1: webauthncose.OctetKey, 3: webauthncose.AlgEdDSA, -1: webauthncose.Ed25519, -2: []byte(key.Public().(ed25519.PublicKey)),
		})...)
		response["attestationObject"] = b64(passkeyCBOR(t, map[string]any{"fmt": "none", "authData": authData, "attStmt": map[string]any{}}))
	} else {
		response["authenticatorData"] = b64(authData)
		response["userHandle"] = b64(handle)
		clientHash := sha256.Sum256(data)
		response["signature"] = b64(ed25519.Sign(key, append(authData, clientHash[:]...)))
	}
	return map[string]any{"id": c.ID, "response": map[string]any{
		"id": b64(id), "rawId": b64(id), "type": "public-key", "response": response, "clientExtensionResults": map[string]any{},
	}}
}

// Each replica owns its database connection, login provider and HTTP app.
func identityStores(t *testing.T) (services.SessionStore, services.SessionStore) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "identity.db")
	open := func() services.SessionStore {
		db, err := dbconn.Open("sqlite", file)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		store, err := services.NewSQLSessionStore(db, "sqlite", "identity")
		if err != nil {
			t.Fatal(err)
		}
		if err = store.AutoMigrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		return store
	}
	return open(), open()
}

func TestPasskeyEnrollmentAndDiscoverableLogin(t *testing.T) {
	t.Run("local", func(t *testing.T) { testPasskeys(t, nil, nil) })
	t.Run("two servers", func(t *testing.T) {
		first, second := identityStores(t)
		testPasskeys(t, first, second)
	})
}

func testPasskeys(t *testing.T, first, second services.SessionStore) {
	const (
		origin = "https://forest.example"
		enroll = "/auth/passkeys/enroll"
		login  = "/auth/providers/passkey"
	)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	credentialID := []byte(rand.Text())
	account := PasskeyAccount{
		User:   services.User{ID: "7", TenantID: "shop", Email: "test@example.org"},
		Handle: []byte(rand.Text()),
	}
	var enrollments, logins int
	opts := PasskeyOptions{
		Config: webauthn.Config{RPID: "forest.example", RPDisplayName: "Forest", RPOrigins: []string{origin}},
		Lookup: func(_ context.Context, id, handle []byte) (PasskeyAccount, error) {
			if !bytes.Equal(id, credentialID) {
				return PasskeyAccount{}, errors.New("unknown credential")
			}
			return account, nil
		},
		Account: func(_ context.Context, verified services.User) (PasskeyAccount, error) {
			a := account
			a.User = verified
			return a, nil
		},
		Save: func(_ context.Context, u services.User, credential webauthn.Credential, enrolling bool) error {
			if u.ID != account.User.ID || u.TenantID != account.User.TenantID || !bytes.Equal(credential.ID, credentialID) {
				t.Fatal("unexpected credential owner")
			}
			if enrolling {
				enrollments++
			} else {
				logins++
			}
			account.Credentials = []webauthn.Credential{credential}
			return nil
		},
	}
	for _, url := range []string{"*", "http://forest.example", "https://*.example", "https://forest.example/attacker"} {
		bad := opts
		bad.Config.RPOrigins = []string{url}
		if _, err := NewPasskeys(bad); err == nil {
			t.Fatalf("accepted unsafe origin %q", url)
		}
	}
	var verified services.User
	replica := func(store services.SessionStore) *forest.App {
		opts.Sessions = store
		p, err := NewPasskeys(opts)
		if err != nil {
			t.Fatal(err)
		}
		app := forest.New(nil)
		s, err := services.New(services.Options{Sessions: store, Providers: map[string]services.Provider{"passkey": p}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		if err := s.Register(app.Router()); err != nil {
			t.Fatal(err)
		}
		if err := p.RegisterEnrollment(app.Router(), nil); err == nil {
			t.Fatal("accepted unauthenticated enrollment")
		}
		if err := p.RegisterEnrollment(app.Router(), func(*forest.Ctx) (services.User, error) { return verified, nil }); err != nil {
			t.Fatal(err)
		}

		return app
	}
	app := replica(first)
	peer := app
	if second != nil {
		peer = replica(second)
	}
	post := func(path string, v any, status int) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", path, bytes.NewReader(passkeyJSON(t, v)))
		r.Header.Set("Content-Type", "application/json")
		app.ServeHTTP(w, r)
		app, peer = peer, app
		if w.Code != status {
			t.Fatalf("%s status %d, wanted %d", path, w.Code, status)
		}
		return w.Body.Bytes()
	}
	begin := func(path string) testPasskeyChallenge {
		t.Helper()
		var c testPasskeyChallenge
		if err := json.Unmarshal(post(path+"/begin", struct{}{}, 201), &c); err != nil {
			t.Fatal(err)
		}
		pk := c.Challenge.PublicKey
		if c.ID == "" || pk.Challenge == "" {
			t.Fatal("missing challenge")
		}
		if path == enroll && (pk.AuthenticatorSelection.UserVerification != "required" || pk.AuthenticatorSelection.ResidentKey != "required") {
			t.Fatal("weak enrollment")
		}
		if path == login && pk.UserVerification != "required" {
			t.Fatal("missing verification requirement")
		}
		return c
	}
	post(enroll+"/begin", struct{}{}, 401)
	verified = account.User
	post(enroll+"/begin", map[string]string{"id": "victim"}, 400)
	for _, change := range []func(){
		func() { verified.ID = "8" },
		func() { verified.TenantID = "another" },
	} {
		c := begin(enroll)
		change()
		body := passkeyAnswer(t, key, credentialID, account.Handle, c, origin, true, 0)
		post(enroll+"/complete", body, 400)
		verified = account.User
		post(enroll+"/complete", body, 400)
	}
	post(enroll+"/complete", passkeyAnswer(t, key, credentialID, account.Handle, begin(enroll), origin, false, 0), 400)
	post(enroll+"/complete", passkeyAnswer(t, key, credentialID, account.Handle, begin(enroll), "https://another.example", true, 0), 400)
	registration := passkeyAnswer(t, key, credentialID, account.Handle, begin(enroll), origin, true, 0)
	post(enroll+"/complete", registration, 201)
	post(enroll+"/complete", registration, 400)
	if enrollments != 1 {
		t.Fatal("expected one successful enrollment")
	}
	post(login+"/complete", passkeyAnswer(t, key, credentialID, []byte("other"), begin(login), origin, true, 1), 401)
	post(login+"/complete", passkeyAnswer(t, key, credentialID, account.Handle, begin(login), origin, false, 1), 401)
	post(login+"/complete", passkeyAnswer(t, key, credentialID, account.Handle, begin(login), "https://another.example", true, 1), 401)
	_, wrongKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	post(login+"/complete", passkeyAnswer(t, wrongKey, credentialID, account.Handle, begin(login), origin, true, 1), 401)
	answer := passkeyAnswer(t, key, credentialID, account.Handle, begin(login), origin, true, 1)
	var session services.Session
	if err := json.Unmarshal(post(login+"/complete", answer, 201), &session); err != nil || session.User.ID != "7" || session.User.TenantID != "shop" || session.AccessToken == "" {
		t.Fatalf("expected verified user session: %v", err)
	}
	post(login+"/complete", answer, 401)
	post(login+"/complete", passkeyAnswer(t, key, credentialID, account.Handle, begin(login), origin, true, 1), 401)
	if logins != 1 || account.Credentials[0].Authenticator.SignCount != 1 {
		t.Fatal("unexpected credential counter")
	}
}

package identity

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/nuulabhq/goforest/blueprint/services"
	"github.com/pquerna/otp/totp"
	"golang.org/x/oauth2"
)

func TestOIDCExchange(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	authorize := make(chan url.Values, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issuer := "https://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		out := json.NewEncoder(w)
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			out.Encode(map[string]string{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys"})
		case "/keys":
			out.Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, Use: "sig"}}})
		case "/token":
			var params url.Values
			select {
			case params = <-authorize:
			default:
				t.Error("unexpected code exchange")
				http.Error(w, "expired", 400)
				return
			}
			verifier := r.FormValue("code_verifier")
			if verifier == "" || oauth2.S256ChallengeFromVerifier(verifier) != params.Get("code_challenge") {
				t.Error("PKCE mismatch")
			}
			claims := map[string]any{"iss": issuer, "aud": "shop", "sub": "bob", "exp": time.Now().Unix() + 300, "nonce": params.Get("nonce")}
			switch code := r.FormValue("code"); code {
			case "nonce", "iss", "aud":
				claims[code] = "unexpected"
			case "exp":
				claims[code] = 1
			case "multiple":
				claims["aud"] = []string{"shop", "another"}
			case "valid":
			default:
				t.Errorf("unexpected callback code %s", code)
			}
			raw, err := jwt.Signed(signer).Claims(claims).Serialize()
			if err != nil {
				t.Error(err)
			}
			out.Encode(map[string]string{"access_token": "dummy", "token_type": "Bearer", "id_token": raw})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	ctx := oidc.ClientContext(t.Context(), server.Client())
	called := 0
	provider, err := NewOIDC(ctx, OIDCOptions{Issuer: server.URL, ClientID: "shop", RedirectURL: server.URL + "/callback", Resolve: func(_ context.Context, id *oidc.IDToken) (services.User, error) {
		called++
		return services.User{ID: id.Subject}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"state", "nonce", "iss", "aud", "multiple", "exp", "valid"} {
		challenge, secret, err := provider.Begin(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		link, err := url.Parse(challenge.(Redirect).URL)
		if err != nil {
			t.Fatal(err)
		}
		q := link.Query()
		state := q.Get("state")
		if state == "" || state != challenge.(Redirect).State || q.Get("nonce") == "" || q.Get("code_challenge_method") != "S256" || q.Get("scope") != "openid" {
			t.Fatal("missing OAuth parameters")
		}
		if code == "state" {
			state = "invalid"
		} else {
			authorize <- q
		}
		callback, _ := json.Marshal(map[string]string{"code": code, "state": state})
		user, err := provider.Complete(ctx, secret, callback)
		if code == "valid" {
			if err != nil || user.ID != "bob" {
				t.Fatalf("valid exchange: %v %v", user, err)
			}
		} else if err == nil {
			t.Fatalf("accepted bad %s", code)
		}
	}
	if called != 1 {
		t.Fatalf("resolved %d accounts", called)
	}
}

func TestFactorsRejectReplay(t *testing.T) {
	now := time.Unix(1730000012, 0).UTC()
	const seed = "JBSWY3DPEHPK3PXP"
	otp, err := totp.GenerateCode(seed, now)
	if err != nil {
		t.Fatal(err)
	}
	recovery, digest := NewRecoveryCode()
	steps := map[int64]bool{}
	f := Factors{
		Secret: func(context.Context, services.User) (string, error) { return seed, nil },
		ConsumeStep: func(_ context.Context, _ services.User, step int64) bool {
			if steps[step] {
				return false
			}
			steps[step] = true
			return true
		},
		ConsumeRecovery: func(_ context.Context, _ services.User, d string) bool {
			if d != digest {
				return false
			}
			digest = ""
			return true
		},
	}
	for _, code := range []string{otp, recovery} {
		u := services.User{ID: "one"}
		if f.checkAt(t.Context(), u, "", now) == nil || f.checkAt(t.Context(), services.User{}, code, now) == nil {
			t.Fatal("missing factor or user")
		}
		if f.checkAt(t.Context(), u, code, now) != nil {
			t.Fatal("rejected first use")
		}
		if f.checkAt(t.Context(), u, code, now.Add(time.Second)) == nil {
			t.Fatal("accepted replay")
		}
	}
}

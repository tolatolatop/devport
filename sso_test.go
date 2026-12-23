package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"golang.org/x/oauth2"
)

func TestOIDCDiscoverySignedLoginAndSync(t *testing.T) {
	f := setup(t)
	f.call(f.admin, "PUT", "groups/ops", Group{Role: "operator"}, 200)
	f.call(f.admin, "POST", "organizations", obj{"name": "lab", "title": "Lab"}, 200)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "test"))
	if err != nil {
		t.Fatal(err)
	}
	var provider *httptest.Server
	var mu sync.Mutex
	var nonce, challenge, group string
	provider = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(obj{"issuer": provider.URL, "authorization_endpoint": provider.URL + "/login", "token_endpoint": provider.URL + "/token", "jwks_uri": provider.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, Use: "sig", KeyID: "test", Algorithm: "RS256"}}})
		case "/token":
			mu.Lock()
			defer mu.Unlock()
			if oauth2.S256ChallengeFromVerifier(r.PostFormValue("code_verifier")) != challenge {
				t.Error("PKCE missing")
				w.WriteHeader(400)
				return
			}
			claims := obj{"iss": provider.URL, "sub": "subject", "aud": "devport-test", "email": "sso@example.test", "preferred_username": "sso", "email_verified": true, "exp": time.Now().Unix() + 150, "iat": time.Now().Unix(), "nonce": nonce, "groups": []string{group}}
			signed, err := signer.Sign([]byte(encode(claims)))
			if err != nil {
				t.Error(err)
				return
			}
			token, err := signed.CompactSerialize()
			if err != nil {
				t.Error(err)
				return
			}
			json.NewEncoder(w).Encode(obj{"id_token": token, "access_token": "test-only", "token_type": "Bearer", "expires_in": 300})
		default:
			w.WriteHeader(404)
		}
	}))
	defer provider.Close()
	t.Setenv("DP_OIDC_ISSUER", provider.URL)
	t.Setenv("DP_OIDC_CLIENT_ID", "devport-test")
	t.Setenv("DP_OIDC_SIGNUP", "true")
	t.Setenv("DP_OIDC_RULES", encode([]rule{{Claim: "groups", Value: "engineering", Org: defaultOrg, Role: "developer", Groups: []string{"ops"}}, {Claim: "groups", Value: "review", Org: "lab", Role: "auditor"}}))
	f.a.initSSO(context.Background())
	f.a.routes()
	login := func(g string, bad bool) string {
		t.Helper()
		rw := f.request("", "", "GET", "/auth/oidc", nil)
		if rw.Code != 302 {
			t.Fatalf("oidc start %d", rw.Code)
		}
		start, err := url.Parse(rw.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		args := start.Query()
		mu.Lock()
		nonce = args.Get("nonce")
		group = g
		challenge = args.Get("code_challenge")
		if bad {
			nonce = "wrong-nonce"
		}
		mu.Unlock()
		callback := func() *httptest.ResponseRecorder {
			r := httptest.NewRequest("GET", f.a.cfg.URL.String()+"/auth/callback?code=test&state="+args.Get("state"), nil)
			r.AddCookie(rw.Result().Cookies()[0])
			result := httptest.NewRecorder()
			f.a.ServeHTTP(result, r)
			return result
		}
		res := callback()
		if bad {
			if res.Code != 401 {
				t.Fatalf("nonce mismatch: %d", res.Code)
			}
			return ""
		}
		if res.Code != 303 {
			t.Fatalf("callback %d", res.Code)
		}
		if callback().Code != 403 {
			t.Fatal("state replay")
		}
		for _, c := range res.Result().Cookies() {
			if c.Name == sessionName {
				return c.Value
			}
		}
		t.Fatal("missing SSO cookie")
		return ""
	}
	login("engineering", true)
	first := login("engineering", false)
	i, ok := f.a.session(digest(first), defaultOrg, "")
	if !ok || !i.can(manage) || i.Admin {
		t.Fatal("group sync failed")
	}
	second := login("review", false)
	if _, ok = f.a.session(digest(first), defaultOrg, ""); ok {
		t.Fatal("stale membership retained")
	}
	i, ok = f.a.session(digest(second), "lab", "")
	if !ok || !i.can(audit) || i.can(create) {
		t.Fatal("role sync failed")
	}
}

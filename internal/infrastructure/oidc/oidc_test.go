package oidc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func TestLogin(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: "k"}}, nil)
	var sent url.Values // parameters of the last login request
	audience := "client"
	mux := http.NewServeMux()
	idp := httptest.NewServer(mux)
	defer idp.Close()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"issuer": idp.URL, "authorization_endpoint": idp.URL + "/authorize", "token_endpoint": idp.URL + "/token",
			"jwks_uri": idp.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: key.Public(), KeyID: "k", Algorithm: "RS256"}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if base64.RawURLEncoding.EncodeToString(sum[:]) != sent.Get("code_challenge") {
			http.Error(w, "bad verifier", http.StatusBadRequest)
			return
		}
		token, _ := jwt.Signed(signer).Claims(map[string]any{"iss": idp.URL, "aud": audience, "sub": "1", "nonce": sent.Get("nonce"),
			"exp": time.Now().Add(time.Minute).Unix(), "preferred_username": "someone", "groups": []string{"admin"}}).Serialize()
		reply(w, map[string]any{"access_token": "x", "token_type": "Bearer", "id_token": token})
	})

	p := &Provider{Issuer: idp.URL, ClientID: "client", RedirectURL: "https://proxy.example.com/auth/callback"}
	const verifier = "0123456789012345678901234567890123456789012345"
	login, err := p.LoginURL("state", "nonce", verifier)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(login)
	sent = u.Query()
	if sent.Get("scope") != "openid profile groups" || sent.Get("redirect_uri") != p.RedirectURL || sent.Get("code_challenge_method") != "S256" {
		t.Errorf("login URL: %s", login)
	}
	ctx := context.Background()
	if who, err := p.Identify(ctx, "code", "nonce", verifier); err != nil || who.Name != "someone" || who.Groups[0] != "admin" {
		t.Errorf("got %+v, %v", who, err)
	}
	if _, err := p.Identify(ctx, "code", "other", verifier); err == nil {
		t.Error("a token for another login must be refused")
	}
	if _, err := p.Identify(ctx, "code", "nonce", verifier+"x"); err == nil {
		t.Error("a wrong verifier must be refused")
	}
	audience = "other-app"
	if _, err := p.Identify(ctx, "code", "nonce", verifier); err == nil {
		t.Error("a token for another app must be refused")
	}
}

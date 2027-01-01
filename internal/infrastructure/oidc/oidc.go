// Package oidc signs people in with an OpenID Connect provider like Pocket ID.
package oidc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/Neokil/haproxy-companion/internal/application"
)

// Provider uses the authorization code flow with PKCE. Without a client secret
// it acts as a public client.
type Provider struct {
	Issuer, ClientID, ClientSecret, RedirectURL string

	mu       sync.Mutex
	provider *oidc.Provider
}

var httpClient = &http.Client{Timeout: 10 * time.Second}

// connect reads the provider's metadata on first use, because the provider may
// itself only be reachable once HAProxy is up.
func (p *Provider) connect() (*oidc.Provider, *oauth2.Config, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.provider == nil {
		// The provider keeps this context to refresh its keys.
		provider, err := oidc.NewProvider(oidc.ClientContext(context.Background(), httpClient), p.Issuer)
		if err != nil {
			return nil, nil, fmt.Errorf("identity provider unavailable: %w", err)
		}
		p.provider = provider
	}
	return p.provider, &oauth2.Config{
		ClientID: p.ClientID, ClientSecret: p.ClientSecret, RedirectURL: p.RedirectURL,
		Endpoint: p.provider.Endpoint(), Scopes: []string{oidc.ScopeOpenID, "profile", "groups"},
	}, nil
}

// LoginURL is where to send the browser to sign in.
func (p *Provider) LoginURL(state, nonce, verifier string) (string, error) {
	_, cfg, err := p.connect()
	if err != nil {
		return "", err
	}
	return cfg.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), nil
}

// Identify redeems the code the browser came back with.
func (p *Provider) Identify(ctx context.Context, code, nonce, verifier string) (application.Identity, error) {
	none := application.Identity{}
	provider, cfg, err := p.connect()
	if err != nil {
		return none, err
	}
	token, err := cfg.Exchange(oidc.ClientContext(ctx, httpClient), code, oauth2.VerifierOption(verifier))
	if err != nil {
		return none, err
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return none, errors.New("no ID token received")
	}
	id, err := provider.Verifier(&oidc.Config{ClientID: p.ClientID}).Verify(ctx, raw)
	if err != nil {
		return none, err
	}
	if id.Nonce != nonce {
		return none, errors.New("nonce mismatch")
	}
	var claims struct {
		Username string   `json:"preferred_username"`
		Groups   []string `json:"groups"`
	}
	if err := id.Claims(&claims); err != nil {
		return none, err
	}
	if claims.Username == "" {
		claims.Username = id.Subject
	}
	return application.Identity{Name: claims.Username, Groups: claims.Groups}, nil
}

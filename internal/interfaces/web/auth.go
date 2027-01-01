package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Neokil/haproxy-companion/internal/application"
)

const (
	sessionCookie = "haproxy_companion_session"
	loginCookie   = "haproxy_companion_login"
	// Group membership is only read at login, so sessions are short.
	sessionLife = 4 * time.Hour
	loginLife   = 10 * time.Minute
)

// IdentityProvider signs people in, see package oidc.
type IdentityProvider interface {
	LoginURL(state, nonce, verifier string) (string, error)
	Identify(ctx context.Context, code, nonce, verifier string) (application.Identity, error)
}

// Auth keeps the sessions of signed-in administrators in memory.
type Auth struct {
	Provider  IdentityProvider
	Policy    application.AdminPolicy
	PublicURL string // without a trailing slash

	mu       sync.Mutex
	sessions map[string]session
}

type session struct {
	who     application.Identity
	expires time.Time
}

func (a *Auth) cookie(name, value string, life time.Duration) *http.Cookie {
	return &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: int(life.Seconds()), HttpOnly: true,
		Secure:   strings.HasPrefix(a.PublicURL, "https://"),
		SameSite: http.SameSiteLaxMode, // the provider redirects back to us
	}
}

func (a *Auth) identity(r *http.Request) (application.Identity, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return application.Identity{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[c.Value]
	return s.who, ok && time.Now().Before(s.expires)
}

func (a *Auth) login(w http.ResponseWriter, r *http.Request) {
	// rand.Text is base32; twice is long enough for a PKCE verifier.
	state, nonce, verifier := rand.Text(), rand.Text(), rand.Text()+rand.Text()
	target, err := a.Provider.LoginURL(state, nonce, verifier)
	if err != nil {
		log.Print(err)
		message(w, http.StatusBadGateway, "The identity provider can't be reached. Please try again later.")
		return
	}
	http.SetCookie(w, a.cookie(loginCookie, state+"."+nonce+"."+verifier, loginLife))
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (a *Auth) callback(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, a.cookie(loginCookie, "", -time.Second))
	var parts []string
	if c, err := r.Cookie(loginCookie); err == nil {
		parts = strings.Split(c.Value, ".")
	}
	q := r.URL.Query()
	if len(parts) != 3 || subtle.ConstantTimeCompare([]byte(parts[0]), []byte(q.Get("state"))) != 1 {
		message(w, http.StatusBadRequest, "This login has expired. Please start again at "+a.PublicURL+"/config")
		return
	}
	if q.Get("error") != "" {
		message(w, http.StatusForbidden, "The identity provider refused the login. Please start again at "+a.PublicURL+"/config")
		return
	}
	who, err := a.Provider.Identify(r.Context(), q.Get("code"), parts[1], parts[2])
	if err != nil {
		log.Printf("login failed: %v", err)
		message(w, http.StatusBadGateway, "Login failed, see the service log for details.")
		return
	}
	if !a.Policy.Allows(who) {
		log.Printf("login refused: %q is not in the group %q", who.Name, a.Policy)
		message(w, http.StatusForbidden, "You are signed in, but only members of the group \""+string(a.Policy)+"\" may configure HAProxy.")
		return
	}
	id := rand.Text()
	now := time.Now()
	a.mu.Lock()
	if a.sessions == nil {
		a.sessions = map[string]session{}
	}
	for old, s := range a.sessions {
		if now.After(s.expires) {
			delete(a.sessions, old)
		}
	}
	a.sessions[id] = session{who, now.Add(sessionLife)}
	a.mu.Unlock()
	http.SetCookie(w, a.cookie(sessionCookie, id, sessionLife))
	http.Redirect(w, r, "/config", http.StatusSeeOther)
}

func (a *Auth) logout(w http.ResponseWriter, r *http.Request, _ application.Identity) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		a.mu.Lock()
		delete(a.sessions, c.Value)
		a.mu.Unlock()
	}
	http.SetCookie(w, a.cookie(sessionCookie, "", -time.Second))
	w.WriteHeader(http.StatusNoContent)
}

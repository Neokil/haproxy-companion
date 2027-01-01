// Package web serves the public dashboard and the configuration editor.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/Neokil/haproxy-companion/internal/application"
	"github.com/Neokil/haproxy-companion/internal/domain/config"
)

//go:embed static
var static embed.FS

// A change may take a while: validate, reload, wait and possibly roll back. It
// must finish even if the browser goes away.
const changeTimeout = 50 * time.Second

type server struct {
	monitor *application.Monitor
	config  application.Configurator
	auth    *Auth
}

// New builds the handler. Without auth, only the dashboard is available.
func New(m *application.Monitor, c application.Configurator, auth *Auth) http.Handler {
	s := &server{m, c, auth}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", file("dashboard.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /api/stats", s.stats)
	mux.HandleFunc("GET /config", s.configPage)
	mux.HandleFunc("GET /static/config.js", file("config.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /static/config.css", file("config.css", "text/css; charset=utf-8"))
	if auth != nil {
		mux.HandleFunc("GET /auth/login", auth.login)
		mux.HandleFunc("GET /auth/callback", auth.callback)
		mux.HandleFunc("POST /auth/logout", s.admin(auth.logout))
		mux.HandleFunc("GET /api/config", s.admin(s.load))
		mux.HandleFunc("POST /api/config/edit", s.admin(s.edit))
		mux.HandleFunc("POST /api/config/check", s.admin(s.check))
		mux.HandleFunc("POST /api/config/apply", s.admin(s.apply))
		mux.HandleFunc("GET /api/config/backups", s.admin(s.backups))
		mux.HandleFunc("GET /api/config/backups/{name}", s.admin(s.backup))
	}
	return secure(mux)
}

func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		scripts := "'self'"
		if r.URL.Path == "/" {
			scripts = "'unsafe-inline'" // the dashboard is a single static file
		}
		h.Set("Content-Security-Policy", "default-src 'none'; script-src "+scripts+"; style-src 'self' 'unsafe-inline'; connect-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func file(name, contentType string) http.HandlerFunc {
	body, err := static.ReadFile("static/" + name)
	if err != nil {
		panic(err) // embedded at build time
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(body)
	}
}

func (s *server) stats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.monitor.Report(r.URL.Query().Get("range"), time.Now()))
}

func (s *server) configPage(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil {
		message(w, http.StatusServiceUnavailable, "The editor is turned off. Set public_url, oidc_issuer and oidc_client_id in /etc/conf.d/haproxy-companion and restart the service.")
		return
	}
	if _, ok := s.auth.identity(r); !ok {
		// Absolute, because the login only works under the public URL.
		http.Redirect(w, r, s.auth.PublicURL+"/auth/login", http.StatusSeeOther)
		return
	}
	file("config.html", "text/html; charset=utf-8")(w, r)
}

type adminHandler func(http.ResponseWriter, *http.Request, application.Identity)

// admin only lets signed-in administrators through. The custom header keeps
// other sites from sending requests with the administrator's cookie.
func (s *server) admin(next adminHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who, ok := s.auth.identity(r)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Your session has expired."})
			return
		}
		if r.Method == http.MethodPost && r.Header.Get("X-Requested-With") != "haproxy-companion" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-site request refused"})
			return
		}
		next(w, r, who)
	}
}

func (s *server) load(w http.ResponseWriter, r *http.Request, who application.Identity) {
	rev, err := s.config.Load(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	draft, err := s.config.Edit(rev.Content, application.Edit{})
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": who.Name, "version": rev.Version, "content": draft.Content, "overview": draft.Overview})
}

type draftRequest struct {
	Content string           `json:"content"`
	Version string           `json:"version"`
	Edit    application.Edit `json:"edit"`
}

func read(w http.ResponseWriter, r *http.Request) (q draftRequest, ok bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4*config.MaxSize))
	if err == nil {
		err = json.Unmarshal(body, &q)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
	}
	return q, err == nil
}

func (s *server) edit(w http.ResponseWriter, r *http.Request, _ application.Identity) {
	if q, ok := read(w, r); ok {
		draft, err := s.config.Edit(q.Content, q.Edit)
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, draft)
	}
}

func (s *server) check(w http.ResponseWriter, r *http.Request, _ application.Identity) {
	if q, ok := read(w, r); ok {
		ctx, cancel := context.WithTimeout(r.Context(), changeTimeout)
		defer cancel()
		out, err := s.config.Check(ctx, q.Content)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"output": out})
	}
}

func (s *server) apply(w http.ResponseWriter, r *http.Request, who application.Identity) {
	if q, ok := read(w, r); ok {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), changeTimeout)
		defer cancel()
		rev, err := s.config.ApplyAs(ctx, who, q.Content, q.Version)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rev)
	}
}

func (s *server) backups(w http.ResponseWriter, r *http.Request, _ application.Identity) {
	names, err := s.config.Backups(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, names)
}

func (s *server) backup(w http.ResponseWriter, r *http.Request, _ application.Identity) {
	content, err := s.config.Backup(r.Context(), r.PathValue("name"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"content": content})
}

func fail(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, config.ErrConflict):
		status = http.StatusConflict
	case errors.Is(err, config.ErrInvalid), errors.Is(err, config.ErrRejected), errors.Is(err, config.ErrRollback):
		status = http.StatusUnprocessableEntity
	default:
		log.Print(err)
	}
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func message(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, text+"\n")
}

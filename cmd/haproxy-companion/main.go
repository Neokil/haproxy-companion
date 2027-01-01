// Command haproxy-companion serves the traffic dashboard and the HAProxy
// configuration editor. It runs without privileges.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Neokil/haproxy-companion/internal/application"
	"github.com/Neokil/haproxy-companion/internal/domain/traffic"
	"github.com/Neokil/haproxy-companion/internal/infrastructure/haproxyctl"
	"github.com/Neokil/haproxy-companion/internal/infrastructure/historyfile"
	"github.com/Neokil/haproxy-companion/internal/infrastructure/oidc"
	"github.com/Neokil/haproxy-companion/internal/infrastructure/statsocket"
	"github.com/Neokil/haproxy-companion/internal/interfaces/web"
)

func main() {
	env := os.Getenv
	socket := flag.String("socket", "/run/haproxy-companion.sock", "HAProxy read-only Unix socket")
	listen := flag.String("listen", "127.0.0.1:8405", "address to serve on")
	dir := flag.String("data", "/var/lib/haproxy-companion", "history directory")
	helper := flag.String("helper", "doas -n /opt/haproxy-companion/haproxy-companion-helper", "command that runs the privileged helper")
	publicURL := flag.String("public-url", env("HAPROXY_COMPANION_PUBLIC_URL"), "URL this service is opened with, for the login")
	issuer := flag.String("oidc-issuer", env("HAPROXY_COMPANION_OIDC_ISSUER"), "OpenID Connect issuer URL")
	clientID := flag.String("oidc-client-id", env("HAPROXY_COMPANION_OIDC_CLIENT_ID"), "OpenID Connect client ID")
	secretFile := flag.String("oidc-secret-file", "/etc/haproxy-companion/oidc-client-secret", "file with the client secret; empty or missing for a public client")
	group := flag.String("admin-group", env("HAPROXY_COMPANION_ADMIN_GROUP"), "group that may edit the configuration (default Admin)")
	checkSocket := flag.Bool("check-socket", false, "read and validate one HAProxy snapshot, then exit")
	importDir := flag.String("import-history", "", "merge the history in this directory into -data, then exit")
	test := flag.Bool("self-test", false, "check parsing and storage, then exit")
	flag.Parse()

	sampler := statsocket.Client(*socket)
	switch {
	case *test:
		if err := selfTest(); err != nil {
			log.Fatal(err)
		}
		fmt.Println("Self-test passed.")
		return
	case *checkSocket:
		snap, err := sampler.Sample()
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("HAProxy socket OK: %d backends\n", len(snap.Stats))
		return
	}

	repo, err := historyfile.Open(*dir)
	if err != nil {
		log.Fatal(err)
	}
	if *importDir != "" {
		n, err := repo.Import(*importDir, time.Now().Unix()/60-traffic.Retention)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("History merged: %d minutes\n", n)
		return
	}

	var auth *web.Auth
	if *publicURL != "" && *issuer != "" && *clientID != "" {
		secret, err := os.ReadFile(*secretFile)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Fatal(err)
		}
		if *group == "" {
			*group = "Admin"
		}
		base := strings.TrimRight(*publicURL, "/")
		auth = &web.Auth{
			Provider:  &oidc.Provider{Issuer: *issuer, ClientID: *clientID, ClientSecret: strings.TrimSpace(string(secret)), RedirectURL: base + "/auth/callback"},
			Policy:    application.AdminPolicy(*group),
			PublicURL: base,
		}
	} else {
		log.Print("OpenID Connect is not configured: the configuration editor is turned off")
	}

	monitor, err := application.NewMonitor(sampler, repo, time.Now())
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	collected := make(chan struct{})
	go func() { monitor.Run(ctx); close(collected) }()

	server := &http.Server{
		Addr:              *listen,
		Handler:           web.New(monitor, application.Configurator{ConfigStore: haproxyctl.Client(strings.Fields(*helper))}, auth),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 60 * time.Second, IdleTimeout: 30 * time.Second,
	}
	failed := make(chan error, 1)
	go func() {
		log.Printf("listening on %s", *listen)
		failed <- server.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
	case err = <-failed:
		stop()
	}
	<-collected
	_ = server.Close()
	if err != nil {
		log.Fatal(err)
	}
}

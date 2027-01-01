// Command haproxy-companion-helper is the only part that runs as root. The web
// service may run it without arguments through doas; its paths are fixed here
// so that the service can't choose them. The subcommands are for the installer.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/Neokil/haproxy-companion/internal/infrastructure/haproxyctl"
)

func main() {
	manager := haproxyctl.Manager{
		ConfigPath: "/etc/haproxy/haproxy.cfg",
		BackupDir:  "/etc/haproxy/companion-backups",
		LockPath:   "/run/haproxy-companion-helper.lock",
		Socket:     "/run/haproxy-companion.sock",
		CheckCmd:   []string{"/usr/sbin/haproxy", "-c", "-f"},
		ReloadCmd:  []string{"/sbin/rc-service", "haproxy", "reload"},
		ReloadWait: 10 * time.Second,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var err error
	switch {
	case len(os.Args) == 1:
		err = haproxyctl.Serve(ctx, manager, os.Stdin, os.Stdout)
	case len(os.Args) == 3 && os.Args[1] == "install-socket":
		err = manager.InstallSocket(ctx, os.Args[2])
	case len(os.Args) == 3 && os.Args[1] == "remove-socket":
		err = manager.RemoveSocket(ctx, os.Args[2])
	default:
		err = fmt.Errorf("usage: %s [install-socket GROUP | remove-socket PATH]", os.Args[0])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

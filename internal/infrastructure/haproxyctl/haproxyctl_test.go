package haproxyctl

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Neokil/haproxy-companion/internal/domain/config"
)

// setup fakes HAProxy: a check fails for files containing "broken", a reload
// for files containing "noreload", and every successful reload changes the PID.
func setup(t *testing.T) (Manager, string) {
	t.Helper()
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	listener, err := net.Listen("unix", path("sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	_ = os.WriteFile(path("pid"), []byte("x"), 0o600)
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			pid, _ := os.ReadFile(path("pid"))
			_, _ = c.Read(make([]byte, 64))
			_, _ = io.WriteString(c, "Pid: "+strings.TrimSpace(string(pid))+"\n\n")
			c.Close()
		}
	}()
	text := "global\n    stats socket " + path("sock") + "\n"
	if err := os.WriteFile(path("haproxy.cfg"), []byte(text), 0o640); err != nil {
		t.Fatal(err)
	}
	return Manager{
		ConfigPath: path("haproxy.cfg"), BackupDir: path("backups"), LockPath: path("lock"), Socket: path("sock"),
		CheckCmd:   []string{"sh", "-c", `! grep -H broken "$0"`},
		ReloadCmd:  []string{"sh", "-c", `! grep noreload "$0" && printf x >> "$1"`, path("haproxy.cfg"), path("pid")},
		ReloadWait: time.Second,
	}, text
}

func TestApply(t *testing.T) {
	ctx := context.Background()
	m, text := setup(t)
	live := func() string { raw, _ := os.ReadFile(m.ConfigPath); return string(raw) }
	base, _ := m.Load(ctx)

	for add, want := range map[string]error{
		"backend broken\n":                  config.ErrInvalid,
		"backend noreload\n":                config.ErrRollback,
		"program x\n":                       config.ErrRejected,
		"global\n    lua-load /tmp/x.lua\n": config.ErrRejected,
	} {
		_, err := m.Apply(ctx, text+add, base.Version)
		if !errors.Is(err, want) {
			t.Errorf("%q: got %v, want %v", add, err, want)
		}
		if live() != text {
			t.Fatalf("%q: configuration was not restored", add)
		}
	}

	rev, err := m.Apply(ctx, text+"backend ok\n", base.Version)
	if err != nil || live() != text+"backend ok\n" {
		t.Fatalf("apply: %v", err)
	}
	if st, _ := os.Stat(m.ConfigPath); st.Mode().Perm() != 0o640 {
		t.Errorf("mode changed to %v", st.Mode())
	}
	if _, err := m.Apply(ctx, text, base.Version); !errors.Is(err, config.ErrConflict) {
		t.Errorf("outdated base: %v", err)
	}
	names, _ := m.Backups(ctx)
	if got, err := m.Backup(ctx, names[0]); err != nil || got != text {
		t.Errorf("backup: %v %q", err, got)
	}
	if _, err := m.Backup(ctx, "../haproxy.cfg"); err == nil {
		t.Error("backups must stay in their directory")
	}
	if _, err := m.Apply(ctx, text, rev.Version); err != nil {
		t.Error(err)
	}
}

func TestHungReloadIsRolledBack(t *testing.T) {
	m, text := setup(t)
	m.ReloadCmd = []string{"true"} // claims success, but no new process appears
	m.ReloadWait = 300 * time.Millisecond
	base, _ := m.Load(context.Background())
	_, err := m.Apply(context.Background(), text+"backend ok\n", base.Version)
	if raw, _ := os.ReadFile(m.ConfigPath); !errors.Is(err, config.ErrRollback) || string(raw) != text {
		t.Errorf("got %v", err)
	}
}

func TestSockets(t *testing.T) {
	m, text := setup(t)
	ctx := context.Background()
	extra := "    stats socket /run/old.sock level user\n"
	_ = os.WriteFile(m.ConfigPath, []byte(text+extra), 0o600)
	if err := m.RemoveSocket(ctx, "/run/old.sock"); err != nil {
		t.Fatal(err)
	}
	if err := m.InstallSocket(ctx, "g"); err != nil { // already there
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(m.ConfigPath); string(raw) != text {
		t.Errorf("got %q", raw)
	}
}

func TestHelperKeepsErrors(t *testing.T) {
	m, text := setup(t)
	var out bytes.Buffer
	if err := Serve(context.Background(), m, strings.NewReader(`{"op":"apply","base":"x"}`), &out); err != nil {
		t.Fatal(err)
	}
	reply := filepath.Join(t.TempDir(), "reply")
	_ = os.WriteFile(reply, out.Bytes(), 0o600)
	if _, err := (Client{"cat", reply}).Apply(context.Background(), text, "x"); !errors.Is(err, config.ErrConflict) {
		t.Errorf("got %v", err)
	}
	if _, err := (Client{"false"}).Load(context.Background()); err == nil {
		t.Error("expected an error when the helper fails")
	}
}

// Package haproxyctl manages the live haproxy.cfg. Manager does the work and
// needs root; Client reaches it from the unprivileged service through a helper.
package haproxyctl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Neokil/haproxy-companion/internal/application"
	"github.com/Neokil/haproxy-companion/internal/domain/config"
	"github.com/Neokil/haproxy-companion/internal/infrastructure/statsocket"
)

const keepBackups = 50

var backupName = regexp.MustCompile(`^haproxy\.cfg\.[0-9]{8}-[0-9]{6}\.[0-9]{3}$`)

// Manager implements application.ConfigStore directly on the system.
type Manager struct {
	ConfigPath string
	BackupDir  string
	LockPath   string
	Socket     string
	CheckCmd   []string // gets the file name appended
	ReloadCmd  []string
	ReloadWait time.Duration
}

func version(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func (m Manager) Load(context.Context) (application.Revision, error) {
	raw, err := os.ReadFile(m.ConfigPath)
	return application.Revision{Content: string(raw), Version: version(raw)}, err
}

func (m Manager) Check(ctx context.Context, content string) (string, error) {
	current, err := m.Load(ctx)
	if err != nil {
		return "", err
	}
	if err := m.allowed(current.Content, content); err != nil {
		return "", err
	}
	return m.check(ctx, content)
}

// allowed must pass before HAProxy sees the text: even checking runs Lua.
func (m Manager) allowed(current, next string) error {
	before, err := config.Parse(current)
	if err != nil {
		return err
	}
	after, err := config.Parse(next)
	if err != nil {
		return fmt.Errorf("%w: %v", config.ErrRejected, err)
	}
	return before.CheckReplacement(after, m.Socket)
}

func (m Manager) check(ctx context.Context, content string) (string, error) {
	if err := os.MkdirAll(m.BackupDir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(m.BackupDir, ".check-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(content)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return "", err
	}
	out, err := run(ctx, append(slices.Clone(m.CheckCmd), tmp.Name()))
	out = strings.ReplaceAll(out, tmp.Name(), filepath.Base(m.ConfigPath))
	if err != nil {
		return out, fmt.Errorf("%w:\n%s", config.ErrInvalid, out)
	}
	return out, nil
}

func run(ctx context.Context, command []string) (string, error) {
	out, err := exec.CommandContext(ctx, command[0], command[1:]...).CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil && text == "" {
		text = err.Error()
	}
	return text, err
}

func (m Manager) Apply(ctx context.Context, content, baseVersion string) (application.Revision, error) {
	return m.change(ctx, func(current application.Revision) (string, error) {
		if current.Version != baseVersion {
			return "", config.ErrConflict
		}
		return content, m.allowed(current.Content, content)
	})
}

// InstallSocket makes sure HAProxy offers the statistics socket.
func (m Manager) InstallSocket(ctx context.Context, group string) error {
	return m.edit(ctx, func(d *config.Document) error {
		if d.HasStatsSocket(m.Socket) {
			return nil
		}
		return d.AddStatsSocket(m.Socket, group)
	})
}

// RemoveSocket removes the statistics socket of another installation.
func (m Manager) RemoveSocket(ctx context.Context, path string) error {
	return m.edit(ctx, func(d *config.Document) error {
		d.RemoveStatsSocket(path)
		return nil
	})
}

func (m Manager) edit(ctx context.Context, edit func(*config.Document) error) error {
	_, err := m.change(ctx, func(current application.Revision) (string, error) {
		doc, err := config.Parse(current.Content)
		if err != nil {
			return "", err
		}
		err = edit(doc)
		return doc.String(), err
	})
	return err
}

func (m Manager) change(ctx context.Context, next func(application.Revision) (string, error)) (application.Revision, error) {
	none := application.Revision{}
	lock, err := os.OpenFile(m.LockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return none, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return none, err
	}
	current, err := m.Load(ctx)
	if err != nil {
		return none, err
	}
	content, err := next(current)
	if err != nil {
		return none, err
	}
	if content == current.Content {
		return current, nil
	}
	if _, err := m.check(ctx, content); err != nil {
		return none, err
	}
	if err := m.backup(current.Content); err != nil {
		return none, fmt.Errorf("backup failed, nothing was changed: %w", err)
	}
	if err := m.replace(content); err != nil {
		return none, err
	}
	if err := m.reload(ctx); err != nil {
		// Roll back even if ctx ended in the meantime.
		undo, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if undoErr := m.replace(current.Content); undoErr != nil {
			return none, fmt.Errorf("reload failed (%v) and the previous configuration could not be restored: %w", err, undoErr)
		}
		if undoErr := m.reload(undo); undoErr != nil {
			return none, fmt.Errorf("%w, but reloading it failed too, check HAProxy on the server: %v; %v", config.ErrRollback, err, undoErr)
		}
		return none, fmt.Errorf("%w: %v", config.ErrRollback, err)
	}
	return application.Revision{Content: content, Version: version([]byte(content))}, nil
}

// replace swaps the file atomically, keeping owner and mode.
func (m Manager) replace(content string) error {
	path, err := filepath.EvalSymlinks(m.ConfigPath)
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".haproxy-companion-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		err = tmp.Chown(int(st.Uid), int(st.Gid))
	}
	_, werr := tmp.WriteString(content)
	if err := errors.Join(err, werr, tmp.Chmod(info.Mode().Perm()), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// reload reloads HAProxy and waits until a new process answers on the socket.
func (m Manager) reload(ctx context.Context) error {
	socket := statsocket.Client(m.Socket)
	before, _ := socket.PID() // fails if the socket is only being added
	if out, err := run(ctx, m.ReloadCmd); err != nil {
		return fmt.Errorf("reload failed: %s", out)
	}
	for deadline := time.Now().Add(m.ReloadWait); ; time.Sleep(200 * time.Millisecond) {
		pid, err := socket.PID()
		if err == nil && pid != before {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("the reloaded HAProxy did not answer on its statistics socket")
		}
	}
}

func (m Manager) backup(content string) error {
	if err := os.MkdirAll(m.BackupDir, 0o700); err != nil {
		return err
	}
	name := "haproxy.cfg." + time.Now().Format("20060102-150405.000")
	f, err := os.OpenFile(filepath.Join(m.BackupDir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	names, err := m.Backups(context.Background())
	for i := keepBackups; i < len(names); i++ {
		err = errors.Join(err, os.Remove(filepath.Join(m.BackupDir, names[i])))
	}
	return err
}

// Backups lists the saved configurations, newest first.
func (m Manager) Backups(context.Context) ([]string, error) {
	entries, err := os.ReadDir(m.BackupDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	names := []string{}
	for _, e := range entries {
		if backupName.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	slices.Reverse(names)
	return names, nil
}

func (m Manager) Backup(_ context.Context, name string) (string, error) {
	if !backupName.MatchString(name) {
		return "", fmt.Errorf("%w: unknown backup", config.ErrRejected)
	}
	raw, err := os.ReadFile(filepath.Join(m.BackupDir, name))
	return string(raw), err
}

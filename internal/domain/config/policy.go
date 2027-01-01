package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Errors a configuration change can be refused with.
var (
	ErrConflict = errors.New("the configuration was changed on the server in the meantime, copy what you need and reload this page")
	ErrRejected = errors.New("change not allowed")
	ErrInvalid  = errors.New("HAProxy rejected the configuration")
	ErrRollback = errors.New("HAProxy did not accept the new configuration, the previous one was restored")
)

// protected directives make HAProxy run code, write files or change its
// privileges, some of them as root and even while only checking a file.
var protected = map[string]bool{
	"program": true, "command": true, "external-check": true,
	"insecure-fork-wanted": true, "insecure-setuid-wanted": true,
	"user": true, "group": true, "uid": true, "gid": true, "chroot": true,
	"ssl-engine": true, "ssl-provider": true, "ssl-provider-path": true,
	"setenv": true, "presetenv": true, "pidfile": true, "backing-file": true,
	"server-state-file": true, "server-state-base": true, "shm-stats-file": true,
}

func (d *Document) protectedLines() []string {
	var out []string
	kind := ""
	for _, l := range d.lines {
		if len(l.tokens) == 0 {
			continue
		}
		if sectionKinds[l.word(0)] {
			kind = l.word(0)
		}
		words := l.tokens
		if len(words) > 1 && (words[0].text == "no" || words[0].text == "default") {
			words = words[1:]
		}
		key := words[0].text
		if kind == "userlist" && (key == "user" || key == "group") {
			continue
		}
		// A variable as the directive could hide any other directive.
		if protected[key] || strings.HasPrefix(key, "lua-") || strings.Contains(key, "$") {
			out = append(out, kind+": "+l.rest(0))
		}
	}
	return out
}

// CheckReplacement decides whether next may replace d. It is enforced by the
// privileged side, so that the web service can't be used to run code as root.
func (d *Document) CheckReplacement(next *Document, socket string) error {
	before, after := d.protectedLines(), next.protectedLines()
	if !slices.Equal(before, after) {
		changed := ""
		for _, l := range append(slices.Clone(after), before...) {
			if !slices.Contains(before, l) || !slices.Contains(after, l) {
				changed = " (" + l + ")"
				break
			}
		}
		return fmt.Errorf("%w: directives that run code, write files or change privileges can only be edited on the server%s", ErrRejected, changed)
	}
	if !next.HasStatsSocket(socket) {
		return fmt.Errorf("%w: the global section must keep the line \"stats socket %s …\", the dashboard needs it", ErrRejected, socket)
	}
	return nil
}

func (d *Document) statsSocket(path string) (int, bool) {
	for _, s := range d.sections() {
		for i := s.start + 1; s.kind == "global" && i < s.end; i++ {
			if l := d.lines[i]; l.word(0) == "stats" && l.word(1) == "socket" && l.word(2) == path {
				return i, true
			}
		}
	}
	return 0, false
}

func (d *Document) HasStatsSocket(path string) bool {
	_, ok := d.statsSocket(path)
	return ok
}

// AddStatsSocket adds a read-only statistics socket for the given group.
func (d *Document) AddStatsSocket(path, group string) error {
	d.RemoveStatsSocket(path)
	for _, s := range d.sections() {
		if s.kind == "global" {
			d.insert(s.start+1, fmt.Sprintf("    stats socket %s user root group %s mode 660 level user", path, group))
			return nil
		}
	}
	return errors.New("the configuration has no global section")
}

func (d *Document) RemoveStatsSocket(path string) {
	for {
		i, ok := d.statsSocket(path)
		if !ok {
			return
		}
		d.remove(i, i+1)
	}
}

package config

import (
	"strings"
)

// route is a use_backend line that only depends on the host name.
type route struct {
	line    int
	backend string
	terms   []term
	matches []match
}

func (r route) hosts() []string {
	var out []string
	for _, m := range r.matches {
		out = append(out, m.shown(hostNotation)...)
	}
	return out
}

func (d *Document) route(s section, at int) (route, bool) {
	l := d.lines[at]
	r := route{line: at, backend: l.word(1)}
	if l.word(0) != "use_backend" || l.word(2) != "if" || strings.Contains(r.backend, "%") {
		return r, false
	}
	alternatives, ok := terms(l, 3)
	if !ok {
		return r, false
	}
	for _, a := range alternatives {
		if len(a) != 1 {
			return r, false
		}
		found, ok := d.hostTerm(s, at, a[0])
		if !ok {
			return r, false
		}
		r.terms = append(r.terms, a[0])
		r.matches = append(r.matches, found...)
	}
	return r, true
}

func (d *Document) routes(s section) []route {
	var out []route
	for i := s.start + 1; i < s.end; i++ {
		if r, ok := d.route(s, i); ok {
			out = append(out, r)
		}
	}
	return out
}

// hostSource is what new host tests in a frontend compare: the same as its
// existing ones, or the Host header. Plain TCP has no host names.
func (d *Document) hostSource(s section) string {
	for _, r := range d.routes(s) {
		return r.matches[0].fetch
	}
	if d.mode(s) == "http" {
		return "req.hdr(host),field(1,:)"
	}
	return ""
}

// hostTest writes the test for one host name or *.wildcard.
func hostTest(fetch, host string) string {
	if suffix, wild := strings.CutPrefix(host, "*"); wild {
		if strings.HasPrefix(suffix, "-") {
			suffix = "-- " + suffix // or HAProxy takes it for an option
		}
		return fetch + " -m end -i " + suffix
	}
	return fetch + " -i " + host
}

// covers reports whether the wildcard w also matches everything host matches.
func covers(w, host string) bool {
	suffix, wild := strings.CutPrefix(strings.ToLower(w), "*")
	return wild && !strings.EqualFold(w, host) && strings.HasSuffix(strings.ToLower(host), suffix)
}

// addHost sends a host name to a backend. HAProxy uses the first line that
// matches, so a name must come before a wildcard of another backend.
func (d *Document) addHost(frontend, backend, host string) {
	s, _ := d.find(frontend, "frontend")
	all := d.routes(s)
	wild := strings.HasPrefix(host, "*")
	conflict := func(own route) bool {
		for _, r := range all {
			if r.backend == backend {
				continue
			}
			for _, h := range r.hosts() {
				if r.line < own.line && covers(h, host) || r.line > own.line && covers(host, h) {
					return true
				}
			}
		}
		return false
	}
	for _, r := range all {
		if r.backend != backend || conflict(r) {
			continue
		}
		for _, m := range r.matches {
			if m.wild == wild && !strings.HasPrefix(host, "*-") {
				l, last := d.lines[m.line], m.values[len(m.values)-1]
				d.lines[m.line] = parseLine(l.raw[:last.end] + " " + strings.TrimPrefix(host, "*") + l.raw[last.end:])
				return
			}
		}
		test := hostTest(r.matches[0].fetch, host)
		if m := r.matches[0]; m.acl != "" {
			d.insert(m.line+1, d.lines[m.line].indent()+"acl "+m.acl+" "+test)
		} else {
			d.lines[r.line] = d.lines[r.line].with(d.lines[r.line].rest(0) + " || { " + test + " }")
		}
		return
	}
	at := -1
	for _, r := range all {
		at = r.line + 1
		if r.backend != backend {
			for _, h := range r.hosts() {
				if covers(h, host) {
					at = r.line
				}
			}
		}
		if at == r.line {
			break
		}
	}
	for _, key := range []string{"use_backend", "default_backend"} {
		if i, ok := d.directive(s, key); ok && at < 0 {
			at = i
		}
	}
	if at < 0 {
		at = s.end
	}
	d.insert(at, d.indentOf(s)+"use_backend "+backend+" if { "+hostTest(d.hostSource(s), host)+" }")
}

// removeHost stops sending a host name to a backend.
func (d *Document) removeHost(frontend, backend, host string) {
	for d.removeHostOnce(frontend, backend, host) {
	}
}

func (d *Document) removeHostOnce(frontend, backend, host string) bool {
	s, _ := d.find(frontend, "frontend")
	for _, r := range d.routes(s) {
		if r.backend != backend {
			continue
		}
		for _, m := range r.matches {
			for i, h := range m.shown(hostNotation) {
				if !strings.EqualFold(h, host) {
					continue
				}
				if len(m.values) > 1 {
					l, v := d.lines[m.line], m.values[i]
					before, after := strings.TrimRight(l.raw[:v.start], " \t"), l.raw[v.end:]
					if i == 0 && strings.HasPrefix(m.values[1].text, "-") && !strings.HasSuffix(before, " --") {
						before += " --"
					}
					d.lines[m.line] = parseLine(before + after)
				} else {
					d.removeMatch(s, r, m)
				}
				return true
			}
		}
	}
	return false
}

// removeMatch removes a test that has no values left.
func (d *Document) removeMatch(s section, r route, gone match) {
	siblings := 0
	for _, m := range r.matches {
		if m.acl == gone.acl {
			siblings++
		}
	}
	if gone.acl != "" && siblings > 1 {
		d.remove(gone.line, gone.line+1)
		return
	}
	var keep []string
	l := d.lines[r.line]
	for _, t := range r.terms {
		mine := gone.acl != "" && t[0].text == gone.acl ||
			gone.acl == "" && t.inline() && t[0].start < gone.values[0].start && gone.values[0].start < t[len(t)-1].start
		if !mine {
			keep = append(keep, l.raw[t[0].start:t[len(t)-1].end])
		}
	}
	if len(keep) == 0 {
		d.remove(r.line, r.line+1)
	} else {
		d.lines[r.line] = l.with("use_backend " + r.backend + " if " + strings.Join(keep, " || "))
	}
	if gone.acl != "" {
		d.dropUnusedACL(s.kind, s.name, gone.acl)
	}
}

// removeRoutes removes all host routes from a frontend to a backend.
func (d *Document) removeRoutes(frontend, backend string) {
	s, ok := d.find(frontend, "frontend")
	if !ok {
		return
	}
	var acls []string
	all := d.routes(s)
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].backend == backend {
			acls = append(acls, aclNames(d.lines[all[i].line], 3)...)
			d.remove(all[i].line, all[i].line+1)
		}
	}
	for _, a := range acls {
		d.dropUnusedACL(s.kind, s.name, a)
	}
}

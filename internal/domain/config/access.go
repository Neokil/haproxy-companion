package config

import (
	"slices"
	"strings"
)

// Local networks for "LAN only". Requests through a Cloudflare Tunnel come from
// a local address too, but carry the visitor's address in a header.
const (
	localSources = "!{ src 127.0.0.0/8 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 ::1 fc00::/7 fe80::/10 }"
	lanOnlyWeb   = "http-request deny deny_status 403 if " + localSources + " || { req.hdr(CF-Connecting-IP) -m found }"
	lanOnlyTCP   = "tcp-request content reject if " + localSources
)

func (d *Document) lanOnlyLine(s section) (int, bool) {
	for i := s.start + 1; i < s.end; i++ {
		if text := d.lines[i].rest(0); text == lanOnlyWeb || text == lanOnlyTCP {
			return i, true
		}
	}
	return 0, false
}

func (d *Document) setLANOnly(s section, on bool) {
	i, is := d.lanOnlyLine(s)
	switch {
	case is && !on:
		d.remove(i, i+1)
	case !is && on && d.mode(s) == "http":
		d.insertRules(s, lanOnlyWeb)
	case !is && on:
		d.insertRules(s, lanOnlyTCP)
	}
}

// insertRules puts rules before all others of the section: the first one that
// matches decides.
func (d *Document) insertRules(s section, rules ...string) {
	at, indent := s.end, d.indentOf(s)
	for i := s.end - 1; i > s.start; i-- {
		switch d.lines[i].word(0) {
		case "http-request", "tcp-request", "server":
			at = i
		}
	}
	for i := range rules {
		rules[i] = indent + rules[i]
	}
	d.insert(at, rules...)
}

// block is a line that refuses requests to certain paths.
type block struct {
	line   int
	status string
	paths  []string
	hosts  []string // only in frontends
	from   int      // word where the condition starts
}

func (d *Document) block(s section, at int) (block, bool) {
	l := d.lines[at]
	b := block{line: at, status: "403", from: 3}
	if l.word(0) != "http-request" || l.word(1) != "deny" {
		return b, false
	}
	if l.word(2) == "deny_status" {
		b.status, b.from = l.word(3), 5
	}
	if l.word(b.from-1) != "if" {
		return b, false
	}
	alternatives, ok := terms(l, b.from)
	if !ok {
		return b, false
	}
	addPaths := func(t term) bool {
		found, ok := d.pathTerm(s, at, t)
		for _, m := range found {
			b.paths = append(b.paths, m.shown(pathNotation)...)
		}
		return ok
	}
	if s.kind != "frontend" {
		for _, a := range alternatives {
			if len(a) != 1 || !addPaths(a[0]) {
				return b, false
			}
		}
		return b, true
	}
	// In a frontend, the block must be limited to host names.
	if len(alternatives) != 1 || len(alternatives[0]) != 2 {
		return b, false
	}
	host, path := alternatives[0][0], alternatives[0][1]
	found, ok := d.hostTerm(s, at, host)
	if !ok {
		host, path = path, host
		if found, ok = d.hostTerm(s, at, host); !ok {
			return b, false
		}
	}
	for _, m := range found {
		b.hosts = append(b.hosts, m.shown(hostNotation)...)
	}
	return b, addPaths(path)
}

func (d *Document) blocks(s section) []block {
	var out []block
	for i := s.start + 1; i < s.end; i++ {
		if b, ok := d.block(s, i); ok {
			out = append(out, b)
		}
	}
	return out
}

// frontendBlocks finds the blocks in frontends that affect a backend. They can
// move there if they apply to every host name that reaches it; partial is set
// if some don't.
func (d *Document) frontendBlocks(backend string) (movable map[string][]block, partial bool) {
	movable = map[string][]block{}
	var hosts []string
	onlyHosts := true
	for _, s := range d.sections() {
		if s.kind != "frontend" {
			continue
		}
		for i := s.start + 1; i < s.end; i++ {
			l := d.lines[i]
			if l.word(1) != backend || l.word(0) != "use_backend" && l.word(0) != "default_backend" {
				continue
			}
			r, ok := d.route(s, i)
			onlyHosts = onlyHosts && ok
			hosts = append(hosts, r.hosts()...)
		}
	}
	has := func(list []string, h string) bool {
		return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, h) || covers(x, h) })
	}
	for _, s := range d.sections() {
		if s.kind != "frontend" {
			continue
		}
		for _, b := range d.blocks(s) {
			all, some, more := onlyHosts, false, false
			for _, h := range hosts {
				all = all && has(b.hosts, h)
				some = some || has(b.hosts, h)
			}
			for _, h := range b.hosts {
				more = more || !has(hosts, h)
			}
			if all && some && !more {
				movable[s.name] = append(movable[s.name], b)
			} else if some {
				partial = true
			}
		}
	}
	return movable, partial
}

func (d *Document) blockedPaths(s section) (paths []string, status string, partial bool) {
	paths = []string{}
	found := d.blocks(s)
	moved, partial := d.frontendBlocks(s.name)
	for _, f := range d.sections() {
		if f.kind == "frontend" {
			found = append(found, moved[f.name]...)
		}
	}
	for _, b := range found {
		if status == "" {
			status = b.status
		}
		for _, p := range b.paths {
			if !slices.Contains(paths, p) {
				paths = append(paths, p)
			}
		}
	}
	return paths, status, partial
}

// setBlockedPaths stores the blocked paths in the backend, and removes the
// blocks in frontends they replace.
func (d *Document) setBlockedPaths(s section, paths []string) {
	current, status, _ := d.blockedPaths(s)
	moved, _ := d.frontendBlocks(s.name)
	if slices.Equal(current, paths) && len(moved) == 0 {
		return
	}
	if status == "" {
		status = "404"
	}
	for frontend := range moved {
		f, _ := d.find(frontend, "frontend")
		d.removeBlocks(f, moved[frontend])
	}
	s, _ = d.find(s.name, s.kind)
	d.removeBlocks(s, d.blocks(s))

	var exact, prefix []string
	for _, p := range paths {
		if start, wild := strings.CutSuffix(p, "*"); wild {
			prefix = append(prefix, start)
		} else {
			exact = append(exact, p)
		}
	}
	var rules []string
	if len(exact) > 0 {
		rules = append(rules, "http-request deny deny_status "+status+" if { path -i "+strings.Join(exact, " ")+" }")
	}
	if len(prefix) > 0 {
		rules = append(rules, "http-request deny deny_status "+status+" if { path_beg -i "+strings.Join(prefix, " ")+" }")
	}
	if len(rules) > 0 {
		s, _ = d.find(s.name, s.kind)
		d.insertRules(s, rules...)
	}
}

func (d *Document) removeBlocks(s section, blocks []block) {
	var acls []string
	for i := len(blocks) - 1; i >= 0; i-- {
		acls = append(acls, aclNames(d.lines[blocks[i].line], blocks[i].from)...)
		d.remove(blocks[i].line, blocks[i].line+1)
	}
	for _, a := range acls {
		d.dropUnusedACL(s.kind, s.name, a)
	}
}

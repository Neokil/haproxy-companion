package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Overview is the part of a configuration that can be edited with forms.
type Overview struct {
	Frontends []Frontend `json:"frontends"`
	Backends  []Backend  `json:"backends"`
}

type Frontend struct {
	Name           string   `json:"name"`
	Mode           string   `json:"mode"`
	Binds          []string `json:"binds"`
	DefaultBackend string   `json:"defaultBackend"`
	Rules          []Rule   `json:"rules"`
	// CanAddRule is false where host names are unavailable (plain TCP).
	CanAddRule bool `json:"canAddRule"`
}

// Rule is one use_backend line. Rules that are not a plain host name match are
// not editable and only shown as text.
type Rule struct {
	Line     int      `json:"line"`
	Hosts    []string `json:"hosts"`
	Backend  string   `json:"backend"`
	Editable bool     `json:"editable"`
	Text     string   `json:"text"`
}

// Backend is a backend or listen section. Empty Mode and Balance are inherited.
type Backend struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Mode    string   `json:"mode"`
	Balance string   `json:"balance"`
	Servers []Server `json:"servers"`
	UsedBy  []string `json:"usedBy"`
}

type Server struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	Options string `json:"options"`
}

// Overview extracts frontends, routing rules, backends and servers.
func (d *Document) Overview() Overview {
	o := Overview{Frontends: []Frontend{}, Backends: []Backend{}}
	for _, s := range d.sections() {
		switch s.kind {
		case "frontend":
			f := Frontend{Name: s.name, Mode: d.mode(s), Binds: []string{}, Rules: []Rule{}}
			for i := s.start + 1; i < s.end; i++ {
				switch l := d.lines[i]; l.word(0) {
				case "bind":
					f.Binds = append(f.Binds, l.rest(1))
				case "default_backend":
					f.DefaultBackend = l.word(1)
				case "use_backend":
					f.Rules = append(f.Rules, d.rule(s, i))
				}
			}
			f.CanAddRule = d.hostMatch(s) != ""
			o.Frontends = append(o.Frontends, f)
		case "backend", "listen":
			o.Backends = append(o.Backends, d.backend(s))
		}
	}
	return o
}

func (d *Document) backend(s section) Backend {
	b := Backend{Name: s.name, Kind: s.kind, Servers: []Server{}, UsedBy: d.usersOf(s.name)}
	if i, ok := d.directive(s, "mode"); ok {
		b.Mode = d.lines[i].word(1)
	}
	if i, ok := d.directive(s, "balance"); ok {
		b.Balance = d.lines[i].rest(1)
	}
	for i := s.start + 1; i < s.end; i++ {
		if l := d.lines[i]; l.word(0) == "server" {
			b.Servers = append(b.Servers, Server{Name: l.word(1), Address: l.word(2), Options: l.rest(3)})
		}
	}
	return b
}

// usersOf lists the sections that send traffic to a backend.
func (d *Document) usersOf(backend string) []string {
	users := []string{}
	for _, s := range d.sections() {
		for i := s.start + 1; i < s.end; i++ {
			l := d.lines[i]
			if w := l.word(0); (w == "use_backend" || w == "default_backend") && l.word(1) == backend && !slices.Contains(users, s.name) {
				users = append(users, s.name)
			}
		}
	}
	return users
}

// mode resolves the mode of a proxy section, including its defaults section.
func (d *Document) mode(s section) string {
	if i, ok := d.directive(s, "mode"); ok {
		return d.lines[i].word(1)
	}
	from := ""
	if h := d.lines[s.start]; h.word(2) == "from" {
		from = h.word(3)
	}
	mode := "tcp"
	for _, x := range d.sections() {
		if x.start >= s.start {
			break
		}
		if x.kind == "defaults" && (from == "" || x.name == from) {
			mode = "tcp"
			if i, ok := d.directive(x, "mode"); ok {
				mode = d.lines[i].word(1)
			}
		}
	}
	return mode
}

// match is a recognised "<host fetch> <flags> <hosts>" expression.
type match struct {
	line  int    // where the expression is: the use_backend or the acl line
	first int    // index of the first word of the expression
	test  string // fetch and flags, e.g. "hdr(host) -i"
	hosts []string
}

var hostFetch = regexp.MustCompile(`^(?i:(req\.)?hdr\(host\)|req\.ssl_sni|ssl_fc_sni)(,(lower|host_only|field\(1,:\)))*$`)

func parseMatch(words []token) (test string, hosts []string, ok bool) {
	if len(words) < 2 || !hostFetch.MatchString(words[0].text) {
		return "", nil, false
	}
	n := 1
	for n < len(words) && strings.HasPrefix(words[n].text, "-") {
		switch {
		case words[n].text == "-i":
			n++
		case words[n].text == "-m" && n+1 < len(words) && words[n+1].text == "str":
			n += 2
		default:
			return "", nil, false
		}
	}
	for _, w := range words[n:] {
		hosts = append(hosts, w.text)
	}
	return joinWords(words[:n]), hosts, len(hosts) > 0
}

func joinWords(words []token) string {
	text := make([]string, len(words))
	for i, w := range words {
		text[i] = w.text
	}
	return strings.Join(text, " ")
}

// hostRule recognises "use_backend X if { <host match> }" and "use_backend X if
// name" with a host match acl that nothing else uses.
func (d *Document) hostRule(s section, at int) (match, bool) {
	l := d.lines[at]
	if len(l.tokens) < 4 || l.word(2) != "if" || strings.ContainsAny(l.raw[:l.comment], `"'\%`) {
		return match{}, false
	}
	if last := len(l.tokens) - 1; l.word(3) == "{" && l.word(last) == "}" {
		test, hosts, ok := parseMatch(l.tokens[4:last])
		if slices.Contains(hosts, "{") || slices.Contains(hosts, "}") {
			return match{}, false
		}
		return match{at, 4, test, hosts}, ok
	}
	if len(l.tokens) != 4 {
		return match{}, false
	}
	acl, uses := -1, 0
	for i := s.start + 1; i < s.end; i++ {
		x := d.lines[i]
		if x.word(0) == "acl" && x.word(1) == l.word(3) {
			if acl >= 0 || strings.ContainsAny(x.raw[:x.comment], `"'\`) {
				return match{}, false
			}
			acl = i
			continue
		}
		for _, w := range x.tokens {
			if strings.TrimPrefix(w.text, "!") == l.word(3) {
				uses++
			}
		}
	}
	// A rule whose backend has the acl's name mentions it twice.
	if l.word(1) == l.word(3) {
		uses--
	}
	if acl < 0 || uses != 1 {
		return match{}, false
	}
	test, hosts, ok := parseMatch(d.lines[acl].tokens[2:])
	return match{acl, 2, test, hosts}, ok
}

func (d *Document) rule(s section, at int) Rule {
	l := d.lines[at]
	r := Rule{Line: at, Backend: l.word(1), Hosts: []string{}, Text: l.rest(0)}
	if m, ok := d.hostRule(s, at); ok {
		r.Hosts, r.Editable = m.hosts, true
	}
	return r
}

// hostMatch is the test for new rules in a frontend: the one its existing rules
// use, or the Host header. It is empty if there is no host name to match.
func (d *Document) hostMatch(s section) string {
	for i := s.start + 1; i < s.end; i++ {
		if d.lines[i].word(0) == "use_backend" {
			if m, ok := d.hostRule(s, i); ok {
				return m.test
			}
		}
	}
	if d.mode(s) == "http" {
		return "req.hdr(host),field(1,:) -i"
	}
	return ""
}

var (
	nameRule = regexp.MustCompile(`^[A-Za-z0-9_.:-]+$`)
	hostRule = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_.-]*[A-Za-z0-9])?(:[0-9]+)?$`)
)

// SaveRule changes the rule at the given line, or adds one if line is negative.
func (d *Document) SaveRule(frontend string, at int, hosts []string, backend string) error {
	s, ok := d.find(frontend, "frontend")
	if !ok {
		return fmt.Errorf("frontend %q does not exist", frontend)
	}
	if _, ok := d.find(backend, "backend", "listen"); !ok {
		return fmt.Errorf("backend %q does not exist", backend)
	}
	if len(hosts) == 0 {
		return errors.New("enter at least one host name")
	}
	for _, h := range hosts {
		if strings.Contains(h, "*") {
			return fmt.Errorf("%q: wildcards need the raw editor", h)
		}
		if !hostRule.MatchString(h) {
			return fmt.Errorf("%q is not a valid host name", h)
		}
	}
	list := strings.Join(hosts, " ")
	if at < 0 {
		test := d.hostMatch(s)
		if test == "" {
			return fmt.Errorf("frontend %q is plain TCP and has no host names", frontend)
		}
		d.insert(d.newRuleLine(s), fmt.Sprintf("%suse_backend %s if { %s %s }", d.indentOf(s), backend, test, list))
		return nil
	}
	m, err := d.editableRule(s, at)
	if err != nil {
		return err
	}
	if m.line == at {
		d.lines[at] = d.lines[at].with(fmt.Sprintf("use_backend %s if { %s %s }", backend, m.test, list))
		return nil
	}
	acl := d.lines[m.line]
	d.lines[m.line] = acl.with(fmt.Sprintf("acl %s %s %s", acl.word(1), m.test, list))
	d.lines[at] = d.lines[at].with(fmt.Sprintf("use_backend %s if %s", backend, acl.word(1)))
	return nil
}

// newRuleLine puts new rules after existing host rules, and otherwise first:
// HAProxy uses the first rule that matches.
func (d *Document) newRuleLine(s section) int {
	first, last := -1, -1
	for i := s.start + 1; i < s.end; i++ {
		if d.lines[i].word(0) != "use_backend" {
			continue
		}
		if first < 0 {
			first = i
		}
		if _, ok := d.hostRule(s, i); ok {
			last = i
		}
	}
	if last >= 0 {
		return last + 1
	}
	if first >= 0 {
		return first
	}
	if i, ok := d.directive(s, "default_backend"); ok {
		return i
	}
	return s.end
}

func (d *Document) editableRule(s section, at int) (match, error) {
	if at > s.start && at < s.end && d.lines[at].word(0) == "use_backend" {
		if m, ok := d.hostRule(s, at); ok {
			return m, nil
		}
	}
	return match{}, errors.New("this rule can only be changed in the raw editor")
}

// DeleteRule removes a rule together with the acl only it uses.
func (d *Document) DeleteRule(frontend string, at int) error {
	s, ok := d.find(frontend, "frontend")
	if !ok {
		return fmt.Errorf("frontend %q does not exist", frontend)
	}
	m, err := d.editableRule(s, at)
	if err != nil {
		return err
	}
	d.remove(max(at, m.line), max(at, m.line)+1)
	if m.line != at {
		d.remove(min(at, m.line), min(at, m.line)+1)
	}
	return nil
}

// SetDefaultBackend sets where unmatched requests go; empty removes it.
func (d *Document) SetDefaultBackend(frontend, backend string) error {
	s, ok := d.find(frontend, "frontend")
	if !ok {
		return fmt.Errorf("frontend %q does not exist", frontend)
	}
	if backend != "" {
		if _, ok := d.find(backend, "backend", "listen"); !ok {
			return fmt.Errorf("backend %q does not exist", backend)
		}
		if _, exists := d.directive(s, "default_backend"); !exists {
			d.insert(s.end, d.indentOf(s)+"default_backend "+backend)
			return nil
		}
	}
	d.setDirective(s, "default_backend", backend)
	return nil
}

// cleanArguments reports whether text is safe to place on a directive's line.
func cleanArguments(text string) bool {
	if strings.ContainsAny(text, "\n\r") {
		return false
	}
	// An unquoted # or an open quote would swallow what follows.
	l := parseLine(text + " end")
	return l.comment == len(l.raw) && len(l.tokens) > 0 && l.tokens[len(l.tokens)-1].text == "end"
}

func (b Backend) validate() error {
	if !nameRule.MatchString(b.Name) {
		return errors.New("backend names may only contain letters, digits and _ . : -")
	}
	if b.Mode != "" && b.Mode != "http" && b.Mode != "tcp" {
		return fmt.Errorf("unknown mode %q", b.Mode)
	}
	if !cleanArguments(b.Balance) {
		return errors.New("invalid balance value")
	}
	seen := map[string]bool{}
	for _, s := range b.Servers {
		if !nameRule.MatchString(s.Name) {
			return fmt.Errorf("server name %q may only contain letters, digits and _ . : -", s.Name)
		}
		if seen[s.Name] {
			return fmt.Errorf("server %q exists twice", s.Name)
		}
		seen[s.Name] = true
		if s.Address == "" || strings.ContainsAny(s.Address, " \t\r\n#\"'\\") {
			return fmt.Errorf("server %q needs an address like 10.0.0.5:8080", s.Name)
		}
		if !cleanArguments(s.Options) {
			return fmt.Errorf("server %q has invalid options", s.Name)
		}
	}
	return nil
}

func (s Server) text() string {
	return strings.TrimSpace("server " + s.Name + " " + s.Address + " " + s.Options)
}

// AddBackend appends a new backend section after the existing ones.
func (d *Document) AddBackend(b Backend) error {
	b.Balance = strings.TrimSpace(b.Balance)
	if err := b.validate(); err != nil {
		return err
	}
	if _, exists := d.find(b.Name, "backend", "listen", "frontend"); exists {
		return fmt.Errorf("%q already exists", b.Name)
	}
	at := len(d.lines)
	for at > 0 && strings.TrimSpace(d.lines[at-1].raw) == "" {
		at--
	}
	for _, s := range d.sections() {
		if s.kind == "backend" {
			at = s.end
		}
	}
	text := []string{"", "backend " + b.Name}
	if b.Mode != "" {
		text = append(text, "    mode "+b.Mode)
	}
	if b.Balance != "" {
		text = append(text, "    balance "+b.Balance)
	}
	for _, s := range b.Servers {
		text = append(text, "    "+s.text())
	}
	if at == len(d.lines) {
		text = append(text, "")
	}
	d.insert(at, text...)
	return nil
}

// UpdateBackend changes mode, balance and servers, leaving all other lines and
// unchanged servers as they are.
func (d *Document) UpdateBackend(b Backend) error {
	b.Balance = strings.TrimSpace(b.Balance)
	if err := b.validate(); err != nil {
		return err
	}
	s, ok := d.find(b.Name, "backend", "listen")
	if !ok {
		return fmt.Errorf("backend %q does not exist", b.Name)
	}
	wanted := map[string]Server{}
	for _, x := range b.Servers {
		wanted[x.Name] = x
	}
	insertAt, indent, seen := s.end, d.indentOf(s), false
	for i := s.end - 1; i > s.start; i-- {
		l := d.lines[i]
		if l.word(0) != "server" {
			continue
		}
		if !seen {
			insertAt, seen = i+1, true
		}
		x, keep := wanted[l.word(1)]
		if !keep {
			d.remove(i, i+1)
			insertAt--
			continue
		}
		delete(wanted, x.Name)
		x.Options = strings.TrimSpace(x.Options)
		if x.Address != l.word(2) || x.Options != l.rest(3) {
			d.lines[i] = l.with(x.text())
		}
	}
	var added []string
	for _, x := range b.Servers {
		if _, isNew := wanted[x.Name]; isNew {
			added = append(added, indent+x.text())
		}
	}
	d.insert(insertAt, added...)
	for _, kv := range [][2]string{{"balance", b.Balance}, {"mode", b.Mode}} {
		s, _ = d.find(b.Name, "backend", "listen")
		d.setDirective(s, kv[0], kv[1])
	}
	return nil
}

// DeleteBackend removes a backend that no rule refers to.
func (d *Document) DeleteBackend(name string) error {
	s, ok := d.find(name, "backend")
	if !ok {
		return fmt.Errorf("backend %q does not exist or is a listen section", name)
	}
	if users := d.usersOf(name); len(users) > 0 {
		return fmt.Errorf("backend %q is still used by %s", name, strings.Join(users, ", "))
	}
	end := s.end
	for end < len(d.lines)-1 && strings.TrimSpace(d.lines[end].raw) == "" {
		end++
	}
	start := s.start
	if end == len(d.lines)-1 && strings.TrimSpace(d.lines[end].raw) == "" {
		// Last section of the file: take the blank lines above it instead.
		for start > 0 && strings.TrimSpace(d.lines[start-1].raw) == "" {
			start--
		}
	}
	d.remove(start, end)
	return nil
}

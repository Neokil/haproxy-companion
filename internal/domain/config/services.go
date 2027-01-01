package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Service is what people think of as one entry: an incoming address and where
// it leads. In the file it is the combination of a frontend and a backend.
type Service struct {
	Frontend string `json:"frontend"`
	Backend  string `json:"backend"`

	// Hosts are the incoming names, which may start with a * as wildcard. Services
	// without names are reached by port only.
	Hosts  []string `json:"hosts"`
	ByHost bool     `json:"byHost"`
	// Target is the outgoing address, with https:// if HAProxy connects that way.
	Target string `json:"target"`

	Enabled    bool     `json:"enabled"`
	LANOnly    bool     `json:"lanOnly"`
	Blocked    []string `json:"blocked"`
	Health     bool     `json:"health"`
	HealthPath string   `json:"healthPath"`

	// Web is false for plain TCP, where paths don't exist.
	Web bool `json:"web"`
	// Targets is the number of servers; only a single one can be edited.
	Targets int `json:"targets"`
	// Shared is set if other entries use the same backend and its settings.
	Shared bool `json:"shared"`
	// MoreBlocks is set if the file blocks paths for only some of the names.
	MoreBlocks bool `json:"moreBlocks"`
	// Advanced is the text of a rule that can only be changed in the file.
	Advanced string `json:"advanced"`
}

// Entrance is a frontend: the ports HAProxy listens on.
type Entrance struct {
	Name  string   `json:"name"`
	Ports []string `json:"ports"`
	TLS   bool     `json:"tls"`
	Web   bool     `json:"web"`
	// AcceptsHosts is false where host names can't be told apart.
	AcceptsHosts bool `json:"acceptsHosts"`
}

// Overview is the configuration as a list of services.
type Overview struct {
	Entrances []Entrance `json:"entrances"`
	Services  []Service  `json:"services"`
}

func (d *Document) Overview() Overview {
	o := Overview{Entrances: []Entrance{}, Services: []Service{}}
	uses := map[string]int{}
	for _, s := range d.sections() {
		if s.kind != "frontend" && s.kind != "listen" {
			continue
		}
		o.Entrances = append(o.Entrances, d.entrance(s))
		if s.kind == "listen" {
			if x := d.service(s.name, s); x.Targets > 0 {
				o.Services = append(o.Services, x)
			}
			continue
		}
		rows := map[string]int{}
		for i := s.start + 1; i < s.end; i++ {
			l := d.lines[i]
			key := l.word(0)
			if key != "use_backend" && key != "default_backend" {
				continue
			}
			b, exists := d.find(l.word(1), "backend", "listen")
			r, simple := d.route(s, i)
			if at, ok := rows[r.backend]; ok && simple {
				o.Services[at].Hosts = append(o.Services[at].Hosts, r.hosts()...)
				continue
			}
			x := Service{Frontend: s.name, Backend: l.word(1), Hosts: []string{}, Blocked: []string{}, Enabled: true}
			if exists {
				x = d.service(s.name, b)
			}
			switch {
			case key == "default_backend" && x.Targets == 0:
				continue // nothing is reached here, requests are refused
			case key == "default_backend":
			case simple && exists:
				x.ByHost = true
				x.Hosts = append(x.Hosts, r.hosts()...)
				rows[r.backend] = len(o.Services)
			default:
				x.Advanced = l.rest(0)
			}
			uses[x.Backend]++
			o.Services = append(o.Services, x)
		}
	}
	for i := range o.Services {
		o.Services[i].Shared = uses[o.Services[i].Backend] > 1
	}
	return o
}

func (d *Document) entrance(s section) Entrance {
	e := Entrance{Name: s.name, Ports: []string{}, Web: d.mode(s) == "http"}
	e.AcceptsHosts = s.kind == "frontend" && d.hostSource(s) != ""
	for i := s.start + 1; i < s.end; i++ {
		l := d.lines[i]
		if l.word(0) != "bind" {
			continue
		}
		for _, address := range strings.Split(l.word(1), ",") {
			port := address[strings.LastIndex(address, ":")+1:]
			if _, err := strconv.Atoi(strings.ReplaceAll(port, "-", "")); err == nil && !slices.Contains(e.Ports, port) {
				e.Ports = append(e.Ports, port)
			}
		}
		e.TLS = e.TLS || wordIndex(l, "ssl") > 0
	}
	return e
}

// service reads the settings that are stored in the backend.
func (d *Document) service(frontend string, b section) Service {
	x := Service{Frontend: frontend, Backend: b.name, Hosts: []string{}, Web: d.mode(b) == "http"}
	servers := d.servers(b)
	x.Targets = len(servers)
	var targets []string
	for _, i := range servers {
		l := d.lines[i]
		target := l.word(2)
		if wordIndex(l, "ssl") > 0 {
			target = "https://" + target
		}
		targets = append(targets, target)
		x.Enabled = x.Enabled || wordIndex(l, "disabled") < 0
		x.Health = x.Health || d.checked(b, l)
	}
	x.Target = strings.Join(targets, ", ")
	x.HealthPath = d.healthPath(b)
	_, x.LANOnly = d.lanOnlyLine(b)
	x.Blocked, _, x.MoreBlocks = d.blockedPaths(b)
	return x
}

func (d *Document) servers(s section) []int {
	var out []int
	for i := s.start + 1; i < s.end; i++ {
		if d.lines[i].word(0) == "server" {
			out = append(out, i)
		}
	}
	return out
}

// wordIndex finds an option after the name and address of a server or bind.
func wordIndex(l line, word string) int {
	for i := 2; i < len(l.tokens); i++ {
		if l.tokens[i].text == word {
			return i
		}
	}
	return -1
}

func (d *Document) setWord(at int, word string, on bool) {
	l := d.lines[at]
	switch i := wordIndex(l, word); {
	case on && i < 0:
		d.lines[at] = l.with(l.rest(0) + " " + word)
	case !on && i >= 0:
		d.lines[at] = parseLine(strings.TrimRight(l.raw[:l.tokens[i].start], " \t") + l.raw[l.tokens[i].end:])
	}
}

// checkedByDefault looks for "default-server check" in s and its defaults.
func (d *Document) checkedByDefault(s section) bool {
	places := []section{s}
	if x, ok := d.defaultsOf(s); ok {
		places = append(places, x)
	}
	for _, p := range places {
		for i := p.start + 1; i < p.end; i++ {
			if l := d.lines[i]; l.word(0) == "default-server" && (l.word(1) == "check" || wordIndex(l, "check") > 0) {
				return true
			}
		}
	}
	return false
}

func (d *Document) checked(s section, server line) bool {
	return wordIndex(server, "no-check") < 0 && (wordIndex(server, "check") > 0 || d.checkedByDefault(s))
}

func (d *Document) setChecked(s section, at int, on bool) {
	if d.checked(s, d.lines[at]) == on {
		return
	}
	d.setWord(at, "no-check", false)
	d.setWord(at, "check", false)
	if byDefault := d.checkedByDefault(s); on && !byDefault {
		d.setWord(at, "check", true)
	} else if !on && byDefault {
		d.setWord(at, "no-check", true)
	}
}

func (d *Document) healthLine(s section) (int, bool) {
	for i := s.start + 1; i < s.end; i++ {
		if d.lines[i].word(0) == "option" && d.lines[i].word(1) == "httpchk" {
			return i, true
		}
	}
	return 0, false
}

func (d *Document) healthPath(s section) string {
	i, ok := d.healthLine(s)
	if !ok {
		return ""
	}
	switch l := d.lines[i]; len(l.tokens) {
	case 2:
		return "/"
	case 3:
		return l.word(2)
	default:
		return l.word(3)
	}
}

func (d *Document) setHealthPath(s section, path string) {
	if d.healthPath(s) == path {
		return
	}
	i, ok := d.healthLine(s)
	switch {
	case ok && path == "":
		d.remove(i, i+1)
	case ok:
		d.lines[i] = d.lines[i].with("option httpchk GET " + path)
	default:
		d.insert(s.start+1, d.indentOf(s)+"option httpchk GET "+path)
	}
}

// defaultsOf finds the defaults section that applies to s.
func (d *Document) defaultsOf(s section) (found section, ok bool) {
	from := ""
	if h := d.lines[s.start]; h.word(2) == "from" {
		from = h.word(3)
	}
	for _, x := range d.sections() {
		if x.start >= s.start {
			break
		}
		if x.kind == "defaults" && (from == "" || x.name == from) {
			found, ok = x, true
		}
	}
	return found, ok
}

func (d *Document) mode(s section) string {
	if i, ok := d.directive(s, "mode"); ok {
		return d.lines[i].word(1)
	}
	if x, ok := d.defaultsOf(s); ok {
		if i, ok := d.directive(x, "mode"); ok {
			return d.lines[i].word(1)
		}
	}
	return "tcp"
}

var (
	nameRule   = regexp.MustCompile(`^[A-Za-z0-9_.:-]+$`)
	hostRule   = regexp.MustCompile(`^(\*[.-]?)?[a-z0-9_]([a-z0-9_.-]*[a-z0-9])?$`)
	targetRule = regexp.MustCompile(`^([A-Za-z0-9_]([A-Za-z0-9_.-]*[A-Za-z0-9])?|\[[0-9A-Fa-f:.]+\]):([0-9]{1,5})$`)
	pathRule   = regexp.MustCompile(`^/[A-Za-z0-9._~!&()+,;=:@%/-]*\*?$`)
)

// cleanHost accepts a host name, or a URL as copied from a browser.
func cleanHost(text string, ports []string) (string, error) {
	host := strings.ToLower(strings.TrimSpace(text))
	if _, rest, ok := strings.Cut(host, "://"); ok {
		host = rest
	}
	host = strings.TrimSuffix(host, "/")
	if strings.Contains(host, "/") {
		return "", fmt.Errorf("%q: enter the host name without a path", text)
	}
	if name, port, ok := strings.Cut(host, ":"); ok {
		if !slices.Contains(ports, port) {
			return "", fmt.Errorf("%q: choose the port in the port field", text)
		}
		host = name
	}
	if !hostRule.MatchString(host) {
		if strings.Contains(host, "*") {
			return "", fmt.Errorf("%q: the * must be at the start, like *.example.com or *-dev.example.com", text)
		}
		return "", fmt.Errorf("%q is not a valid host name", text)
	}
	return host, nil
}

// cleanTarget returns the address for the server line. Whether HAProxy uses
// HTTPS to the target can't be changed here.
func cleanTarget(text string, tls bool) (string, error) {
	scheme, address, ok := strings.Cut(strings.TrimSpace(text), "://")
	if !ok {
		address = scheme
	} else if tls != (scheme == "https") || scheme != "http" && scheme != "https" {
		return "", errors.New("changing between http and https for the target needs the raw file")
	}
	address = strings.TrimSuffix(address, "/")
	m := targetRule.FindStringSubmatch(address)
	if m == nil {
		return "", errors.New("the outgoing address must look like 192.0.2.10:8080")
	}
	if port, _ := strconv.Atoi(m[3]); port < 1 || port > 65535 {
		return "", fmt.Errorf("%s is not a valid port", m[3])
	}
	return address, nil
}

func cleanPath(text string) (string, error) {
	path := strings.TrimSpace(text)
	if _, rest, ok := strings.Cut(path, "://"); ok { // a whole URL
		_, rest, _ = strings.Cut(rest, "/")
		path = "/" + rest
	}
	if !pathRule.MatchString(path) {
		return "", fmt.Errorf("%q: enter a path like /admin, or /admin/* for everything below it", text)
	}
	return path, nil
}

// cleanList cleans every entry and drops empty ones and duplicates.
func cleanList(in []string, clean func(string) (string, error)) ([]string, error) {
	out := []string{}
	for _, text := range in {
		if strings.TrimSpace(text) == "" {
			continue
		}
		x, err := clean(text)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out, nil
}

// AddService creates a service. Backend may be empty or a wish for its name.
func (d *Document) AddService(x Service) error {
	s, ok := d.find(x.Frontend, "frontend")
	if !ok || d.hostSource(s) == "" {
		return errors.New("choose a port that can tell host names apart")
	}
	name := strings.TrimSpace(x.Backend)
	if name == "" {
		for _, h := range x.Hosts {
			if host, err := cleanHost(h, d.entrance(s).Ports); err == nil {
				name, _, _ = strings.Cut(strings.TrimLeft(host, "*.-"), ".")
				break
			}
		}
		for base, n := name, 2; d.nameTaken(name); n++ {
			name = fmt.Sprintf("%s-%d", base, n)
		}
	}
	if name == "" {
		return errors.New("enter at least one incoming address")
	}
	if !nameRule.MatchString(name) {
		return errors.New("the name may only contain letters, digits and _ . : -")
	}
	if d.nameTaken(name) {
		return fmt.Errorf("the name %q is already used", name)
	}
	address, err := cleanTarget(x.Target, false)
	if err != nil {
		return err
	}
	at := len(d.lines)
	for at > 0 && strings.TrimSpace(d.lines[at-1].raw) == "" {
		at--
	}
	for _, b := range d.sections() {
		if b.kind == "backend" {
			at = b.end
		}
	}
	text := []string{"", "backend " + name, "    mode " + d.mode(s), "    server origin " + address}
	if at == len(d.lines) {
		text = append(text, "")
	}
	d.insert(at, text...)
	x.Backend = name
	return d.save(x.Frontend, x)
}

func (d *Document) nameTaken(name string) bool {
	_, taken := d.find(name, "backend", "listen", "frontend")
	return taken
}

// UpdateService changes the service that frontend and x.Backend identify.
// x.Frontend may differ to move it to another port.
func (d *Document) UpdateService(frontend string, x Service) error {
	for _, current := range d.Overview().Services {
		if current.Frontend == frontend && current.Backend == x.Backend && current.Advanced == "" && current.ByHost == x.ByHost {
			x.ByHost = current.ByHost
			return d.save(frontend, x)
		}
	}
	return errors.New("this service no longer exists")
}

// save works on a copy, so that a refused change leaves d as it was.
func (d *Document) save(frontend string, x Service) error {
	c := &Document{lines: slices.Clone(d.lines)}
	if err := c.saveBackend(x); err != nil {
		return err
	}
	if x.ByHost {
		if err := c.saveHosts(frontend, x); err != nil {
			return err
		}
	}
	d.lines = c.lines
	return nil
}

func (d *Document) saveBackend(x Service) error {
	find := func() section { s, _ := d.find(x.Backend, "backend", "listen"); return s }
	b := find()
	old := d.service(x.Frontend, b)
	if old.Targets == 1 && x.Target != old.Target {
		address, err := cleanTarget(x.Target, strings.HasPrefix(old.Target, "https://"))
		if err != nil {
			return err
		}
		i := d.servers(b)[0]
		l, t := d.lines[i], d.lines[i].tokens[2]
		d.lines[i] = parseLine(l.raw[:t.start] + address + l.raw[t.end:])
	}
	for _, i := range d.servers(b) {
		if x.Enabled != old.Enabled {
			d.setWord(i, "disabled", !x.Enabled)
		}
		if x.Health != old.Health {
			d.setChecked(b, i, x.Health)
		}
	}
	if old.Web {
		// Before the host names change, while blocks in frontends still match them.
		blocked, err := cleanList(x.Blocked, cleanPath)
		if err != nil {
			return err
		}
		d.setBlockedPaths(b, blocked)
		if path := strings.TrimSpace(x.HealthPath); path != old.HealthPath && x.Health {
			if path != "" && (!pathRule.MatchString(path) || strings.Contains(path, "*")) {
				return errors.New("the health check needs a path like /health")
			}
			d.setHealthPath(find(), path)
		}
	}
	d.setLANOnly(find(), x.LANOnly)
	return nil
}

func (d *Document) saveHosts(frontend string, x Service) error {
	to, ok := d.find(x.Frontend, "frontend")
	if !ok || d.hostSource(to) == "" {
		return errors.New("choose a port that can tell host names apart")
	}
	b, _ := d.find(x.Backend, "backend", "listen")
	if d.mode(b) != d.mode(to) {
		return errors.New("web services and plain TCP services can't share a port")
	}
	var current []string
	for _, r := range d.routes(to) {
		if r.backend == x.Backend {
			current = append(current, r.hosts()...)
		}
	}
	isCurrent := func(h string) bool {
		return slices.ContainsFunc(current, func(c string) bool { return strings.EqualFold(c, h) })
	}
	ports := d.entrance(to).Ports
	hosts, err := cleanList(x.Hosts, func(h string) (string, error) {
		if isCurrent(strings.TrimSpace(h)) { // never complain about what is there
			return strings.ToLower(strings.TrimSpace(h)), nil
		}
		return cleanHost(h, ports)
	})
	if err != nil {
		return err
	}
	if len(hosts) == 0 {
		return errors.New("enter at least one incoming address")
	}
	for _, r := range d.routes(to) {
		for _, h := range r.hosts() {
			if r.backend != x.Backend && slices.Contains(hosts, strings.ToLower(h)) && !isCurrent(h) {
				return fmt.Errorf("%s already leads to %s", h, r.backend)
			}
		}
	}
	if frontend != x.Frontend {
		d.removeRoutes(frontend, x.Backend)
	}
	for _, h := range hosts {
		if !isCurrent(h) {
			d.addHost(x.Frontend, x.Backend, h)
		}
	}
	for _, h := range current {
		// A name that moves between ports is only added to what is there.
		if frontend == x.Frontend && !slices.Contains(hosts, strings.ToLower(h)) {
			d.removeHost(x.Frontend, x.Backend, h)
		}
	}
	return nil
}

// DeleteService removes a service, and its backend if nothing else uses it.
// Without a host name, the port it listens on is closed too if it is unused.
func (d *Document) DeleteService(frontend, backend string, byHost bool) error {
	if s, ok := d.find(frontend, "listen"); ok && frontend == backend {
		d.removeSection(s)
		return nil
	}
	s, ok := d.find(frontend, "frontend")
	if !ok {
		return errors.New("this service no longer exists")
	}
	if byHost {
		moved, _ := d.frontendBlocks(backend)
		for f, blocks := range moved {
			x, _ := d.find(f, "frontend")
			if f == frontend {
				d.removeBlocks(x, blocks)
			}
		}
		d.removeRoutes(frontend, backend)
	} else {
		i, ok := d.directive(s, "default_backend")
		if !ok || d.lines[i].word(1) != backend {
			return errors.New("this service no longer exists")
		}
		d.remove(i, i+1)
		s, _ = d.find(frontend, "frontend")
		if _, more := d.directive(s, "use_backend"); !more && d.mode(s) != "http" {
			d.removeSection(s)
		}
	}
	if b, ok := d.find(backend, "backend"); ok && !d.used(backend) {
		d.removeSection(b)
	}
	return nil
}

// used reports whether any rule sends traffic to a backend.
func (d *Document) used(backend string) bool {
	for _, l := range d.lines {
		if w := l.word(0); (w == "use_backend" || w == "default_backend") && l.word(1) == backend {
			return true
		}
	}
	return false
}

func (d *Document) removeSection(s section) {
	start, end := s.start, s.end
	for end < len(d.lines)-1 && strings.TrimSpace(d.lines[end].raw) == "" {
		end++
	}
	if end == len(d.lines)-1 && strings.TrimSpace(d.lines[end].raw) == "" {
		// Last section of the file: take the blank lines above it instead.
		for start > 0 && strings.TrimSpace(d.lines[start-1].raw) == "" {
			start--
		}
	}
	d.remove(start, end)
}

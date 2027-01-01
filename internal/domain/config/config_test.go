package config

import (
	"errors"
	"strings"
	"testing"
)

const sample = `# My proxy
global
    stats socket /run/haproxy-companion.sock user root group x mode 660 level user
    user haproxy

defaults
    mode http   # everything is http

frontend web
    bind :443 ssl crt /etc/ssl/site.pem
    acl host_media hdr(host) -i media.example.com  # films
    acl is_api path_beg /api
    use_backend media if host_media
    use_backend api if is_api
    use_backend wiki if { hdr(host) -i wiki.example.com docs.example.com }
    default_backend unknown

frontend ssh
    mode tcp
    bind :22
    default_backend git_ssh

# Films
backend media
    balance leastconn
    option httpchk GET "/health check"
    # main server
    server origin 192.0.2.1:8096 check inter 5s # keep
    server spare 192.0.2.2:8096 check

backend wiki
    server origin 192.0.2.3:80

backend api
    server origin 192.0.2.4:80

backend git_ssh
    mode tcp
    server origin 192.0.2.5:22

backend unknown
    http-request deny
`

func parse(t *testing.T, s string) *Document {
	t.Helper()
	d, err := Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func ruleLine(t *testing.T, d *Document, backend string) int {
	t.Helper()
	for _, r := range d.Overview().Frontends[0].Rules {
		if r.Backend == backend {
			return r.Line
		}
	}
	t.Fatalf("no rule for %s", backend)
	return 0
}

// expect checks that an edit replaced exactly one piece of the sample.
func expect(t *testing.T, d *Document, err error, old, new string) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(sample, old) != 1 {
		t.Fatalf("bad test: %q", old)
	}
	if want := strings.Replace(sample, old, new, 1); d.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", d, want)
	}
}

func TestOverview(t *testing.T) {
	d := parse(t, sample)
	if d.String() != sample {
		t.Fatal("parsing changed the text")
	}
	o := d.Overview()
	web, ssh := o.Frontends[0], o.Frontends[1]
	if web.Mode != "http" || !web.CanAddRule || web.DefaultBackend != "unknown" || len(web.Rules) != 3 {
		t.Errorf("web: %+v", web)
	}
	if r := web.Rules[0]; !r.Editable || r.Hosts[0] != "media.example.com" {
		t.Errorf("acl rule: %+v", r)
	}
	if web.Rules[1].Editable {
		t.Error("a path rule must not be editable as a host rule")
	}
	if r := web.Rules[2]; !r.Editable || len(r.Hosts) != 2 {
		t.Errorf("inline rule: %+v", r)
	}
	if ssh.Mode != "tcp" || ssh.CanAddRule {
		t.Errorf("ssh: %+v", ssh)
	}
	media := o.Backends[0]
	if media.Balance != "leastconn" || media.Servers[0].Options != "check inter 5s" || media.UsedBy[0] != "web" {
		t.Errorf("media: %+v", media)
	}
}

func TestRuleEdits(t *testing.T) {
	d := parse(t, sample)
	expect(t, d, d.SaveRule("web", ruleLine(t, d, "media"), []string{"films.example.com"}, "media"),
		"-i media.example.com  # films", "-i films.example.com # films")

	d = parse(t, sample)
	expect(t, d, d.SaveRule("web", ruleLine(t, d, "wiki"), []string{"wiki.example.com"}, "api"),
		"use_backend wiki if { hdr(host) -i wiki.example.com docs.example.com }", "use_backend api if { hdr(host) -i wiki.example.com }")

	d = parse(t, sample)
	expect(t, d, d.SaveRule("web", -1, []string{"new.example.com"}, "api"),
		"docs.example.com }\n", "docs.example.com }\n    use_backend api if { hdr(host) -i new.example.com }\n")

	d = parse(t, sample)
	expect(t, d, d.DeleteRule("web", ruleLine(t, d, "wiki")),
		"    use_backend wiki if { hdr(host) -i wiki.example.com docs.example.com }\n", "")

	d = parse(t, sample)
	if err := d.DeleteRule("web", ruleLine(t, d, "media")); err != nil || strings.Contains(d.String(), "host_media") {
		t.Errorf("rule and acl should be gone: %v\n%s", err, d)
	}

	d = parse(t, sample)
	for name, err := range map[string]error{
		"path rule":       d.DeleteRule("web", ruleLine(t, d, "api")),
		"wildcard":        d.SaveRule("web", -1, []string{"*.example.com"}, "api"),
		"injection":       d.SaveRule("web", -1, []string{"a }\n    lua-load"}, "api"),
		"missing backend": d.SaveRule("web", -1, []string{"a.example.com"}, "nope"),
		"tcp":             d.SaveRule("ssh", -1, []string{"a.example.com"}, "api"),
		"other line":      d.DeleteRule("web", 1),
	} {
		if err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if d.String() != sample {
		t.Error("failed edits must not change anything")
	}
}

func TestSharedACLIsNotEditable(t *testing.T) {
	d := parse(t, "frontend f\n mode http\n acl h hdr(host) -i a.example.com\n http-request deny if h\n use_backend b if h\nbackend b\n")
	if d.Overview().Frontends[0].Rules[0].Editable {
		t.Error("changing the acl would change the deny rule too")
	}
}

func TestBackendEdits(t *testing.T) {
	d := parse(t, sample)
	b := d.Overview().Backends[0]
	expect(t, d, d.UpdateBackend(b), "# My proxy", "# My proxy") // no change

	b.Servers[0].Address = "192.0.2.9:80"
	expect(t, d, d.UpdateBackend(b), "192.0.2.1:8096 check inter 5s # keep", "192.0.2.9:80 check inter 5s # keep")

	d = parse(t, sample)
	b = d.Overview().Backends[0]
	b.Servers = []Server{b.Servers[0], {Name: "third", Address: "192.0.2.8:80", Options: "backup"}}
	expect(t, d, d.UpdateBackend(b), "server spare 192.0.2.2:8096 check", "server third 192.0.2.8:80 backup")

	d = parse(t, sample)
	b = d.Overview().Backends[0]
	b.Balance, b.Mode = "", "http"
	expect(t, d, d.UpdateBackend(b), "    balance leastconn\n", "    mode http\n")

	d = parse(t, sample)
	expect(t, d, d.AddBackend(Backend{Name: "new", Servers: []Server{{Name: "origin", Address: "192.0.2.7:80", Options: "check"}}}),
		"    http-request deny\n", "    http-request deny\n\nbackend new\n    server origin 192.0.2.7:80 check\n")

	if err := d.DeleteBackend("media"); err == nil {
		t.Error("a used backend must not be deleted")
	}
	if err := d.DeleteBackend("new"); err != nil || d.String() != sample {
		t.Errorf("adding and deleting should cancel out: %v\n%s", err, d)
	}
	for _, s := range []Server{{"a b", "x:1", ""}, {"a", "x:1 y", ""}, {"a", "", ""}, {"a", "x:1", "check\nlua-load x"}, {"a", "x:1", "check # x"}, {"a", "x:1", `"open`}, {"a", "x:1", `open\`}} {
		if d.AddBackend(Backend{Name: "bad", Servers: []Server{s}}) == nil {
			t.Errorf("%+v should be refused", s)
		}
	}
}

func TestDefaultBackend(t *testing.T) {
	d := parse(t, sample)
	expect(t, d, d.SetDefaultBackend("web", "api"), "default_backend unknown", "default_backend api")
	d = parse(t, sample)
	expect(t, d, d.SetDefaultBackend("web", ""), "    default_backend unknown\n", "")
	if err := d.SetDefaultBackend("web", "unknown"); err != nil || d.String() != sample {
		t.Errorf("%v\n%s", err, d)
	}
}

func TestPolicy(t *testing.T) {
	const socket = "/run/haproxy-companion.sock"
	d := parse(t, sample)
	if err := d.CheckReplacement(parse(t, sample+"\nbackend more\n"), socket); err != nil {
		t.Error(err)
	}
	if err := d.CheckReplacement(parse(t, strings.Replace(sample, "stats socket", "# stats socket", 1)), socket); !errors.Is(err, ErrRejected) {
		t.Error("the dashboard socket must stay")
	}
	for _, line := range []string{
		"lua-load /tmp/x.lua", `"lua-load" /tmp/x.lua`, `lua\-load /tmp/x.lua`, `lua-lo'ad' /tmp/x.lua`, `"$X" /tmp/x.lua`,
		"user root", "external-check", "insecure-fork-wanted", "setenv X lua-load", "pidfile /etc/passwd", "no insecure-fork-wanted",
	} {
		next := parse(t, strings.Replace(sample, "global\n", "global\n    "+line+"\n", 1))
		if err := d.CheckReplacement(next, socket); !errors.Is(err, ErrRejected) {
			t.Errorf("%s: got %v", line, err)
		}
	}
	if err := d.CheckReplacement(parse(t, sample+"\nprogram x\n    command id\n"), socket); !errors.Is(err, ErrRejected) {
		t.Error("program sections run commands")
	}
	if err := d.CheckReplacement(parse(t, sample+"\nuserlist u\n    user bob password x\n"), socket); err != nil {
		t.Errorf("userlists are harmless: %v", err)
	}
	if _, err := Parse("global\x00"); err == nil {
		t.Error("control characters must be refused")
	}
}

func TestStatsSocket(t *testing.T) {
	d := parse(t, "global\n    daemon\n")
	if err := d.AddStatsSocket("/run/a.sock", "g"); err != nil || !d.HasStatsSocket("/run/a.sock") {
		t.Fatal(err)
	}
	d.RemoveStatsSocket("/run/a.sock")
	if d.String() != "global\n    daemon\n" {
		t.Error(d)
	}
}

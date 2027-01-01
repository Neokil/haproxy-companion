package config

import (
	"errors"
	"reflect"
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
    acl is_films hdr(host) -i films.example.com  # films
    acl blocked_path path -i /y/server.html
    http-request deny deny_status 404 if is_films blocked_path
    acl is_api path_beg /api
    use_backend films if is_films
    use_backend api if is_api
    use_backend wiki if { hdr(host) -i wiki.example.com docs.example.com }
    default_backend unknown

frontend ssh
    mode tcp
    bind :2222
    default_backend git_ssh

# Films
backend films
    balance leastconn
    # main server
    server origin 192.0.2.1:8096 check inter 5s # keep

backend wiki
    server origin 192.0.2.3:80

backend api
    server origin 192.0.2.4:80
    server spare 192.0.2.6:80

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

func service(t *testing.T, d *Document, backend string) Service {
	t.Helper()
	for _, x := range d.Overview().Services {
		if x.Backend == backend {
			return x
		}
	}
	t.Fatalf("no service %s", backend)
	return Service{}
}

// expect checks that an edit only made the given replacements in before.
func expect(t *testing.T, d *Document, err error, before string, pairs ...string) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	want := before
	for i := 0; i < len(pairs); i += 2 {
		if strings.Count(want, pairs[i]) != 1 {
			t.Fatalf("bad test: %q", pairs[i])
		}
		want = strings.Replace(want, pairs[i], pairs[i+1], 1)
	}
	if d.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", d, want)
	}
}

// change edits one service of a configuration.
func change(t *testing.T, text, backend string, edit func(*Service)) (*Document, error) {
	t.Helper()
	d := parse(t, text)
	x := service(t, d, backend)
	frontend := x.Frontend
	edit(&x)
	return d, d.UpdateService(frontend, x)
}

func TestOverview(t *testing.T) {
	d := parse(t, sample)
	if d.String() != sample {
		t.Fatal("parsing changed the text")
	}
	o := d.Overview()
	if len(o.Services) != 4 || len(o.Entrances) != 2 {
		t.Fatalf("%+v", o)
	}
	if e := o.Entrances[0]; !e.TLS || !e.AcceptsHosts || !reflect.DeepEqual(e.Ports, []string{"443"}) {
		t.Errorf("%+v", e)
	}
	if o.Entrances[1].AcceptsHosts {
		t.Error("plain TCP has no host names")
	}
	films := Service{Frontend: "web", Backend: "films", Hosts: []string{"films.example.com"}, ByHost: true, Target: "192.0.2.1:8096", Targets: 1,
		Enabled: true, Health: true, Web: true, Blocked: []string{"/y/server.html"}}
	if x := service(t, d, "films"); !reflect.DeepEqual(x, films) {
		t.Errorf("%+v", x)
	}
	if x := service(t, d, "api"); x.Advanced == "" || x.Targets != 2 {
		t.Errorf("a path rule is advanced: %+v", x)
	}
	if x := service(t, d, "wiki"); len(x.Hosts) != 2 || x.Health {
		t.Errorf("%+v", x)
	}
	if x := service(t, d, "git_ssh"); x.ByHost || x.Web || x.Target != "192.0.2.5:22" {
		t.Errorf("%+v", x)
	}
}

func TestSavingMovesBlocksIntoTheBackend(t *testing.T) {
	moved := []string{
		"    acl blocked_path path -i /y/server.html\n    http-request deny deny_status 404 if is_films blocked_path\n", "",
		"    server origin 192.0.2.1", "    http-request deny deny_status 404 if { path -i /y/server.html }\n    server origin 192.0.2.1",
	}
	d, err := change(t, sample, "films", func(*Service) {})
	expect(t, d, err, sample, moved...)
	if x := service(t, d, "films"); len(x.Blocked) != 1 {
		t.Errorf("%+v", x)
	}
	text := d.String()
	d, err = change(t, text, "films", func(*Service) {})
	expect(t, d, err, text)

	d, err = change(t, text, "films", func(x *Service) { x.Blocked = []string{"https://films.example.com/admin/*", "/y/server.html", ""} })
	expect(t, d, err, text, "{ path -i /y/server.html }\n", "{ path -i /y/server.html }\n    http-request deny deny_status 404 if { path_beg -i /admin/ }\n")

	d, err = change(t, text, "films", func(x *Service) { x.Blocked = nil })
	expect(t, d, err, text, "    http-request deny deny_status 404 if { path -i /y/server.html }\n", "")
}

func TestBlocksForSomeHostsStay(t *testing.T) {
	text := strings.Replace(sample, "    use_backend films if is_films\n", "    use_backend films if is_films\n    use_backend films if { hdr(host) -i admin.example.com }\n", 1)
	d, err := change(t, text, "films", func(x *Service) {
		if !x.MoreBlocks || len(x.Blocked) != 0 || len(x.Hosts) != 2 {
			t.Errorf("%+v", x)
		}
	})
	expect(t, d, err, text)
	// Blocks that also protect another service must not move either.
	text = strings.Replace(sample, "films.example.com  #", "films.example.com wiki.example.com  #", 1)
	text = strings.Replace(text, "use_backend films if is_films", "use_backend films if { hdr(host) -i films.example.com }", 1)
	d, err = change(t, text, "films", func(*Service) {})
	expect(t, d, err, text)
}

func TestSettings(t *testing.T) {
	d, err := change(t, sample, "wiki", func(x *Service) {
		x.Target = "http://192.0.2.9:81/"
		x.Health = true
		x.HealthPath = "/up"
		x.Enabled = false
	})
	expect(t, d, err, sample, "backend wiki\n    server origin 192.0.2.3:80\n", "backend wiki\n    option httpchk GET /up\n    server origin 192.0.2.9:81 disabled check\n")
	if x := service(t, d, "wiki"); x.Enabled || !x.Health || x.HealthPath != "/up" {
		t.Errorf("%+v", x)
	}
	d, err = change(t, d.String(), "wiki", func(x *Service) { x.Target = "192.0.2.3:80"; x.HealthPath = ""; x.Enabled = true })
	expect(t, d, err, sample, "192.0.2.3:80", "192.0.2.3:80 check")
	d, err = change(t, d.String(), "wiki", func(x *Service) { x.Health = false })
	expect(t, d, err, sample)

	d, err = change(t, sample, "wiki", func(x *Service) { x.LANOnly = true })
	expect(t, d, err, sample, "backend wiki\n", "backend wiki\n    "+lanOnlyWeb+"\n")
	d, err = change(t, d.String(), "wiki", func(x *Service) { x.LANOnly = false })
	expect(t, d, err, sample)

	d, err = change(t, sample, "git_ssh", func(x *Service) { x.LANOnly = true; x.Target = "192.0.2.5:23" })
	expect(t, d, err, sample, "    server origin 192.0.2.5:22", "    "+lanOnlyTCP+"\n    server origin 192.0.2.5:23")

	inherited := strings.Replace(sample, "# everything is http\n", "# everything is http\n    default-server check\n", 1)
	d, err = change(t, inherited, "wiki", func(x *Service) { x.Health = false })
	expect(t, d, err, inherited, "192.0.2.3:80", "192.0.2.3:80 no-check")
}

func TestHosts(t *testing.T) {
	// The acl keeps its name, so other lines that use it follow.
	d, err := change(t, sample, "wiki", func(x *Service) { x.Hosts = []string{"https://new.example.com:443/", "DOCS.example.com"} })
	expect(t, d, err, sample, "-i wiki.example.com docs.example.com", "-i docs.example.com new.example.com")

	plain := strings.NewReplacer("    acl blocked_path path -i /y/server.html\n", "", "    http-request deny deny_status 404 if is_films blocked_path\n", "").Replace(sample)
	d, err = change(t, plain, "films", func(x *Service) { x.Hosts = []string{"cinema.example.com"} })
	expect(t, d, err, plain, "films.example.com  # films", "cinema.example.com  # films")

	// A wildcard that would also catch wiki.example.com has to come last.
	d, err = change(t, plain, "films", func(x *Service) { x.Hosts = append(x.Hosts, "*.example.com") })
	expect(t, d, err, plain, "docs.example.com }\n", "docs.example.com }\n    use_backend films if { hdr(host) -m end -i .example.com }\n")
	wild := d.String()
	if x := service(t, d, "films"); !reflect.DeepEqual(x.Hosts, []string{"films.example.com", "*.example.com"}) {
		t.Errorf("%+v", x.Hosts)
	}
	// New names go before it.
	err = d.AddService(Service{Frontend: "web", Hosts: []string{"notes.example.com"}, ByHost: true, Target: "192.0.2.7:80", Enabled: true, Health: true})
	expect(t, d, err, wild, "    use_backend films if { hdr(host) -m", "    use_backend notes if { hdr(host) -i notes.example.com }\n    use_backend films if { hdr(host) -m",
		"    http-request deny\n", "    http-request deny\n\nbackend notes\n    mode http\n    server origin 192.0.2.7:80 check\n")
	if err := d.DeleteService("web", "notes", true); err != nil || d.String() != wild {
		t.Errorf("adding and deleting should cancel out: %v\n%s", err, d)
	}
	// A harmless wildcard joins the existing acl or condition.
	d, err = change(t, plain, "films", func(x *Service) { x.Hosts = []string{"*.films.test"} })
	expect(t, d, err, plain, "    acl is_films hdr(host) -i films.example.com  # films\n", "    acl is_films hdr(host) -m end -i .films.test\n")
	d, err = change(t, plain, "wiki", func(x *Service) { x.Hosts = append(x.Hosts, "*.wiki.test") })
	expect(t, d, err, plain, "docs.example.com }", "docs.example.com } || { hdr(host) -m end -i .wiki.test }")
	d, err = change(t, d.String(), "wiki", func(x *Service) { x.Hosts = []string{"*.wiki.test"} })
	expect(t, d, err, plain, "{ hdr(host) -i wiki.example.com docs.example.com }", "{ hdr(host) -m end -i .wiki.test }")

	for name, hosts := range map[string][]string{
		"none": {" "}, "taken": {"films.example.com"}, "path": {"a.example.com/x"}, "port": {"a.example.com:8080"},
		"wildcard": {"a*.example.com"}, "injection": {"a }\n    lua-load"}, "braces": {"}"},
	} {
		if d, err := change(t, sample, "wiki", func(x *Service) { x.Hosts = hosts }); err == nil || d.String() != sample {
			t.Errorf("%s: should be refused without changes, got %v", name, err)
		}
	}
}

func TestWildcardWithinAName(t *testing.T) {
	d := parse(t, sample)
	for _, host := range []string{"*.example.com", "*-dev.example.com", "app-dev.example.com"} {
		if err := d.AddService(Service{Frontend: "web", Hosts: []string{host}, ByHost: true, Target: "192.0.2.7:80", Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	// The more specific a name is, the earlier it has to come.
	text := d.String()
	exact, part, all := strings.Index(text, "-i app-dev.example.com }"), strings.Index(text, "-m end -i -- -dev.example.com }"), strings.Index(text, "-m end -i .example.com }")
	if exact < 0 || exact > part || part > all {
		t.Errorf("wrong order:\n%s", text)
	}
	if x := service(t, d, "dev"); x.Hosts[0] != "*-dev.example.com" {
		t.Errorf("%+v", x)
	}
	d, err := change(t, strings.Replace(sample, "-i wiki.example.com docs.example.com", "-m end -i .wiki.test -wiki.test", 1), "wiki",
		func(x *Service) { x.Hosts = []string{"*-wiki.test"} })
	expect(t, d, err, sample, "-i wiki.example.com docs.example.com", "-m end -i -- -wiki.test")
	if d.AddService(Service{Frontend: "web", Hosts: []string{"dev-*.example.com"}, ByHost: true, Target: "192.0.2.7:80"}) == nil {
		t.Error("a * in the middle is not supported")
	}
}

func TestMoveToAnotherPort(t *testing.T) {
	text := strings.Replace(sample, "frontend ssh\n", "frontend plain\n    bind :80\n    bind :8080\n\nfrontend ssh\n", 1)
	d, err := change(t, text, "wiki", func(x *Service) { x.Frontend = "plain" })
	expect(t, d, err, text, "    use_backend wiki if { hdr(host) -i wiki.example.com docs.example.com }\n", "",
		"    bind :8080\n", "    bind :8080\n    use_backend wiki if { req.hdr(host),field(1,:) -i wiki.example.com docs.example.com }\n")
	if _, err := change(t, text, "wiki", func(x *Service) { x.Frontend = "ssh" }); err == nil {
		t.Error("plain TCP has no host names")
	}
}

func TestDelete(t *testing.T) {
	d := parse(t, sample)
	err := d.DeleteService("web", "films", true)
	expect(t, d, err, sample, "    acl is_films hdr(host) -i films.example.com  # films\n    acl blocked_path path -i /y/server.html\n    http-request deny deny_status 404 if is_films blocked_path\n", "",
		"    use_backend films if is_films\n", "",
		"backend films\n    balance leastconn\n    # main server\n    server origin 192.0.2.1:8096 check inter 5s # keep\n\n", "")

	d = parse(t, sample)
	err = d.DeleteService("ssh", "git_ssh", false)
	expect(t, d, err, sample, "frontend ssh\n    mode tcp\n    bind :2222\n    default_backend git_ssh\n\n", "", "backend git_ssh\n    mode tcp\n    server origin 192.0.2.5:22\n\n", "")
	if d.DeleteService("ssh", "git_ssh", false) == nil {
		t.Error("expected an error the second time")
	}
}

func TestRefusedValues(t *testing.T) {
	for name, edit := range map[string]func(*Service){
		"no port": func(x *Service) { x.Target = "192.0.2.1" }, "big port": func(x *Service) { x.Target = "a:70000" },
		"options": func(x *Service) { x.Target = "a:80 check\nlua-load x" }, "https": func(x *Service) { x.Target = "https://a:443" },
		"path": func(x *Service) { x.Blocked = []string{"/a }\nlua-load x"} }, "star": func(x *Service) { x.Blocked = []string{"/a*b"} },
		"query": func(x *Service) { x.Blocked = []string{"/a?b=1"} }, "health": func(x *Service) { x.Health, x.HealthPath = true, "/a b" },
	} {
		if d, err := change(t, sample, "wiki", edit); err == nil || d.String() != sample {
			t.Errorf("%s: should be refused without changes, got %v", name, err)
		}
	}
}

func TestListenAndSeveralServers(t *testing.T) {
	text := "listen db\n    bind :5432\n    server a 192.0.2.1:5432\n    server b 192.0.2.2:5432 ssl\n"
	d, err := change(t, text, "db", func(x *Service) {
		if x.Targets != 2 || x.Target != "192.0.2.1:5432, https://192.0.2.2:5432" {
			t.Errorf("%+v", x)
		}
		x.Enabled = false
	})
	expect(t, d, err, text, "1:5432", "1:5432 disabled", "ssl", "ssl disabled")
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

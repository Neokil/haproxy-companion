package web

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Neokil/haproxy-companion/internal/application"
	"github.com/Neokil/haproxy-companion/internal/domain/traffic"
)

type fakes struct{ groups []string }

func (fakes) Sample() (traffic.Snapshot, error)         { return traffic.Snapshot{}, io.EOF }
func (fakes) Append(traffic.Frame) error                { return nil }
func (fakes) Prune(int64) error                         { return nil }
func (fakes) Backups(context.Context) ([]string, error) { return []string{}, nil }

type fakeRepo struct{ fakes }

func (fakeRepo) Load(int64, func(traffic.Frame)) error { return nil }

type fakeStore struct{ fakes }

func (fakeStore) Load(context.Context) (application.Revision, error) {
	return application.Revision{Content: "global\n", Version: "1"}, nil
}
func (fakeStore) Check(context.Context, string) (string, error)  { return "", nil }
func (fakeStore) Backup(context.Context, string) (string, error) { return "", nil }
func (fakeStore) Apply(_ context.Context, content, _ string) (application.Revision, error) {
	return application.Revision{Content: content, Version: "2"}, nil
}

func (f fakes) LoginURL(state, _, _ string) (string, error) {
	return "/auth/callback?code=c&state=" + state, nil
}
func (f fakes) Identify(context.Context, string, string, string) (application.Identity, error) {
	return application.Identity{Name: "someone", Groups: f.groups}, nil
}

func start(t *testing.T, groups ...string) (*http.Client, string) {
	t.Helper()
	m, err := application.NewMonitor(fakes{}, fakeRepo{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	auth := &Auth{Provider: fakes{groups}, Policy: "Admin"}
	s := httptest.NewServer(New(m, application.Configurator{ConfigStore: fakeStore{}}, auth))
	t.Cleanup(s.Close)
	auth.PublicURL = s.URL
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}, s.URL
}

func get(t *testing.T, c *http.Client, url string) (int, string) {
	t.Helper()
	res, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

func post(t *testing.T, c *http.Client, url, header string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(`{"content":"global\n"}`))
	req.Header.Set("X-Requested-With", header)
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func TestDashboardIsPublicAndEditorIsNot(t *testing.T) {
	_, url := start(t)
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for path, want := range map[string]int{
		"/": 200, "/api/stats?range=1h": 200, "/nope": 404,
		"/config": 303, "/api/config": 401, "/api/config/backups": 401, "/api/config/backups/x": 401,
		"/auth/callback?state=&code=x": 400,
	} {
		if got, _ := get(t, c, url+path); got != want {
			t.Errorf("GET %s: %d, want %d", path, got, want)
		}
	}
	for _, path := range []string{"/api/config/edit", "/api/config/check", "/api/config/apply", "/auth/logout"} {
		if got := post(t, c, url+path, "haproxy-companion"); got != 401 {
			t.Errorf("POST %s: %d", path, got)
		}
	}
}

func TestOnlyAdminsGetIn(t *testing.T) {
	for _, groups := range [][]string{nil, {"family", "administrators"}} {
		c, url := start(t, groups...)
		if code, _ := get(t, c, url+"/config"); code != 403 {
			t.Errorf("%v: login gave %d", groups, code)
		}
		if code, _ := get(t, c, url+"/api/config"); code != 401 {
			t.Errorf("%v: API gave %d", groups, code)
		}
	}
	c, url := start(t, "family", "admin")
	if code, body := get(t, c, url+"/config"); code != 200 || !strings.Contains(body, "HAProxy configuration") {
		t.Fatalf("login gave %d %s", code, body)
	}
	if code, body := get(t, c, url+"/api/config"); code != 200 || !strings.Contains(body, "someone") {
		t.Errorf("API gave %d %s", code, body)
	}
	if code := post(t, c, url+"/api/config/apply", ""); code != 403 {
		t.Errorf("cross-site request gave %d", code)
	}
	if code := post(t, c, url+"/api/config/apply", "haproxy-companion"); code != 200 {
		t.Errorf("apply gave %d", code)
	}
	if code := post(t, c, url+"/auth/logout", "haproxy-companion"); code != 204 {
		t.Errorf("logout gave %d", code)
	}
	if code, _ := get(t, c, url+"/api/config"); code != 401 {
		t.Errorf("after logout: %d", code)
	}
}

func TestEditorIsOffWithoutLogin(t *testing.T) {
	m, _ := application.NewMonitor(fakes{}, fakeRepo{}, time.Now())
	s := httptest.NewServer(New(m, application.Configurator{ConfigStore: fakeStore{}}, nil))
	defer s.Close()
	for path, want := range map[string]int{"/": 200, "/config": 503, "/api/config": 404, "/auth/login": 404} {
		if got, _ := get(t, http.DefaultClient, s.URL+path); got != want {
			t.Errorf("GET %s: %d, want %d", path, got, want)
		}
	}
}

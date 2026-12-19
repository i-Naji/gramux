package diag

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/private"
)

func TestBotConnectionAndPairing(t *testing.T) {
	var got struct{ Bots []BotStatus }
	if err := json.Unmarshal([]byte(`{"bots":[
		{"account":"owner","username":"ownerbot","connected":true,"paired":true},
		{"account":"new","username":"newbot","connected":true},
		{"account":"offline","paired":true}
	]}`), &got); err != nil {
		t.Fatal(err)
	}
	o := Options{ConfigPath: filepath.FromSlash("/h/.config/gramux/config.json"), Getenv: func(k string) string { return map[string]string{"HOME": "/h"}[k] }}
	checks := botChecks(o, got.Bots)
	if len(checks) != 3 || checks[0].Status != OK || !strings.HasPrefix(checks[0].Detail, "@ownerbot connected") ||
		checks[1].Status != Warn || checks[1].Next != "gramux login --account new" ||
		checks[2].Status != Fail || checks[2].Detail != "not connected to Telegram" {
		t.Fatal(checks)
	}
}

func TestBaseURLReachesWildcardsOnLoopback(t *testing.T) {
	for listen, want := range map[string]string{
		"127.0.0.1:8787": "http://127.0.0.1:8787",
		"0.0.0.0:9000":   "http://127.0.0.1:9000",
		":9000":          "http://127.0.0.1:9000",
		"[::]:9000":      "http://[::1]:9000",
		"localhost:1":    "http://localhost:1",
	} {
		if got := BaseURL(listen); got != want {
			t.Errorf("%s: %s, want %s", listen, got, want)
		}
	}
}

func TestProbeNeverFollowsRedirects(t *testing.T) {
	followed := false
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		followed = true
	}))
	defer elsewhere.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL, http.StatusFound)
	}))
	defer srv.Close()
	r := Probe(context.Background(), srv.URL, "/healthz", time.Second)
	if r.Status == OK || followed {
		t.Errorf("redirect: %+v, followed %v", r, followed)
	}
	var v struct{}
	if code, _ := getJSON(context.Background(), srv.URL+"/admin/accounts", "secret", time.Second, &v); code != http.StatusFound || followed {
		t.Errorf("token request followed a redirect: %d %v", code, followed)
	}
}

func TestFailedCountsOnlyRequiredChecks(t *testing.T) {
	if Failed([]Check{{Status: Skipped}, {Status: Warn, Required: true}, {Status: Fail}}) {
		t.Error("optional failure failed the report")
	}
	if !Failed([]Check{{Status: Unauthorized, Required: true}}) {
		t.Error("required failure passed")
	}
}

func TestHintsLeaveOutTheDefaultConfiguration(t *testing.T) {
	env := func(k string) string { return map[string]string{"HOME": "/h"}[k] }
	if got := ConfigArg(filepath.FromSlash("/h/.config/gramux/config.json"), env); got != "" {
		t.Errorf("default path: %q", got)
	}
	if got := ConfigArg("/other dir/live.json", env); got != " --config "+configfile.Quote("/other dir/live.json") {
		t.Errorf("other path: %q", got)
	}
}

// An ended login fails the report of an agent that works on the account, with
// what to do about it.
func TestDoctorNamesAnEndedLogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/admin/accounts":
			_, _ = w.Write([]byte(`{"accounts":["main","spare"]}`))
		case "/admin/status":
			_, _ = w.Write([]byte(`{"accounts":[
				{"account":"main","login_ended":{"reason":"USER_DEACTIVATED","since":"2026-12-22T01:00:00Z","message":"it was deleted","action":"remove it"}},
				{"account":"spare","login_ended":{"reason":"SESSION_REVOKED","since":"2026-12-22T01:00:00Z","message":"it was ended","action":"sign in"}}]}`))
		case "/admin/accounts/main/login":
			_, _ = w.Write([]byte(`{"state":"failed","reason":"it was deleted. remove it"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	file, err := configfile.TokenPath(path, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := private.MkdirAll(filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}
	if err := private.Write(file, []byte("gmx_x")); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		AccountList: []config.Account{{Tenant: "home", ID: "main"}, {Tenant: "home", ID: "spare"}},
		Tokens:      []config.Token{{Name: "owner", Tenant: "home", SHA256: config.Hash("gmx_x"), Accounts: []string{"main", "spare"}, Scopes: []string{"accounts"}}},
	}
	agent := config.Token{Name: "helper", Tenant: "home", Accounts: []string{"main"}}
	got := map[string]Check{}
	for _, c := range accountChecks(context.Background(), Options{ConfigPath: path, LoginState: true, Timeout: time.Second}, cfg, srv.URL, agent) {
		got[c.Name] = c
	}
	seen := time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC).Local().Format("2006-01-02 15:04")
	if c := got["status main"]; c.Status != Fail || !c.Required || !strings.Contains(c.Detail, "it was deleted (USER_DEACTIVATED, seen "+seen+")") || c.Next != "remove it" {
		t.Errorf("the agent's account: %+v", c)
	}
	if c := got["status spare"]; c.Status != Fail || c.Required {
		t.Errorf("another account: %+v", c)
	}
	if c := got["login main"]; c.Status != Fail || !c.Required || !strings.Contains(c.Detail, "deleted") {
		t.Errorf("its login: %+v", c)
	}
}

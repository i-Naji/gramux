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

	"github.com/i-Naji/gramux/internal/configfile"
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

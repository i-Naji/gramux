// Package transporttest builds a fixture-backed service behind the real
// HTTP handler, for the tests of both entry points.
package transporttest

import (
	"context"
	"github.com/i-Naji/gramux/internal/actions"
	"github.com/i-Naji/gramux/internal/audit"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/fixture"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/outbox"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	httpapi "github.com/i-Naji/gramux/internal/transport/admin"
	mcpapi "github.com/i-Naji/gramux/internal/transport/mcp"
)

// Tokens of the three callers every test world has.
const (
	OwnerToken = "owner-token" // tenant T1, account U1, every scope
	AgentToken = "agent-token" // tenant T1, account U1, research only
	OtherToken = "other-token" // tenant T2, account U2, every scope
	// TalkerToken may talk to @shop_bot on T1/U1 and nothing else.
	TalkerToken = "talker-token"
	// SenderToken may send to Bob on T1/U1, without deleting.
	SenderToken = "sender-token"
	// ChatsToken may list and find chats on T1/U1, and nothing else.
	ChatsToken = "chats-token"
)

var all = []string{app.ScopeResearch, app.ScopeJoin, app.ScopeDeliver, app.ScopeEvidence, app.ScopeAccounts, app.ScopeChats, app.ScopeRead, app.ScopeFiles, app.ScopeSend, app.ScopeMark, app.ScopeDelete, app.ScopeContacts, app.ScopeOrganize}

// World is one running instance.
type World struct {
	T       testing.TB
	Fixture *fixture.Fixture
	Engine  *fake.Engine
	Service *app.Service
	Runner  *jobs.Runner
	Server  *httptest.Server
	DB      *sqlite.DB
	// Grants may be added to before a token is used.
	Grants Grants
	now    time.Time
}

// Grants maps each test token to its grant.
type Grants map[string]app.Grant

// Grant implements httpapi.Auth.
func (g Grants) Grant(token string) (app.Grant, bool) {
	grant, ok := g[token]
	return grant, ok
}

// New starts an instance on the pinned fixture.
func New(t testing.TB) *World { return NewTimed(t, 0) }

// NewTimed starts an instance whose server gives up writing an answer after
// writeTimeout, as the real one does; 0 never does.
func NewTimed(t testing.TB, writeTimeout time.Duration) *World {
	t.Helper()
	f, err := fixture.Load(filepath.Join(root(t), "testdata", "fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "service.db"))
	if err != nil {
		t.Fatal(err)
	}
	w := &World{T: t, Fixture: f, Engine: fake.New(f), DB: db, now: f.Now}
	now := func() time.Time { return w.now }
	store := jobs.NewStore(db, now)
	limits := app.DefaultLimits()
	w.Service = &app.Service{
		Jobs: store, Limits: limits, Now: now, Login: w.Engine, Research: w.Engine, Chats: w.Engine,
		FilesDir: filepath.Join(t.TempDir(), "files"),
		Actions:  actions.NewStore(db, now),
		Audit:    audit.New(db, now, 0),
		Pause:    func(context.Context, time.Duration) error { return nil },
		Accounts: map[engine.Account]bool{{Tenant: "T1", User: "U1"}: true, {Tenant: "T2", User: "U2"}: true},
	}
	w.Runner = &jobs.Runner{
		Store: store, Owner: "w1", Lease: time.Minute, Retry: time.Second, MaxFailures: 5,
		Handler: &app.Worker{Research: w.Engine, Outbox: outbox.New(db, now, 2*time.Minute), Limits: limits, Now: now},
	}
	grants := Grants{
		OwnerToken:  {Name: "owner", Tenant: "T1", Accounts: []string{"U1"}, Scopes: all, ReadChats: []string{"user:501"}, SendTo: []string{"user:502"}},
		AgentToken:  {Name: "agent", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{app.ScopeResearch}},
		OtherToken:  {Name: "other", Tenant: "T2", Accounts: []string{"U2"}, Scopes: all},
		ChatsToken:  {Name: "chats", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{app.ScopeChats}},
		SenderToken: {Name: "sender", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{app.ScopeSend}, SendTo: []string{"user:502"}},
		TalkerToken: {Name: "talker", Tenant: "T1", Accounts: []string{"U1"},
			Scopes: []string{app.ScopeInteract}, Bots: []string{"@shop_bot"}},
	}
	w.Grants = grants
	w.Server = httptest.NewUnstartedServer(httpapi.New(w.Service, grants, mcpapi.New(w.Service), db))
	w.Server.Config.WriteTimeout = writeTimeout
	w.Server.Start()
	t.Cleanup(func() {
		w.Server.Close()
		_ = db.Close()
	})
	return w
}

// Drain runs every job that is runnable now.
func (w *World) Drain() {
	w.T.Helper()
	for {
		worked, err := w.Runner.RunOne(context.Background())
		if err != nil {
			w.T.Fatalf("run: %v", err)
		}
		if !worked {
			return
		}
	}
}

// Request is the fixture's question as a caller would post it.
func (w *World) Request() map[string]any {
	return map[string]any{
		"account": "U1", "question": w.Fixture.Question,
		"sources": []string{"@a_channel", "https://t.me/+invB", "+invC"},
		"terms":   w.Fixture.QueryTerms,
		"start":   w.Fixture.Start.Format(time.RFC3339), "end": w.Fixture.EndExclusive.Format(time.RFC3339),
		"join": true, "deliver_to": app.SavedMessages,
	}
}

// Client returns an HTTP client that presents the token.
func Client(token string) *http.Client {
	return &http.Client{Transport: bearer{token}}
}

type bearer struct{ token string }

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b.token != "" {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return http.DefaultTransport.RoundTrip(r)
}

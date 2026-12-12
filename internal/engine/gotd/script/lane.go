package script

import (
	"context"
	"sort"
	"time"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/fixture"
	"github.com/i-Naji/gramux/internal/mirror"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// Lane is the real adapter and state store on one
// SQLite file, with a scripted server per fixture account.
type Lane struct {
	Engine  *gotd.Engine
	Servers map[engine.Account]*Server
	UserIDs map[engine.Account]int64
	Store   *state.Store
	Mirror  *mirror.Mirror
	DB      *sqlite.DB
	// Calls is each account's guard on its calls, as the live client has.
	// Its pacing is off unless a test turns it on.
	Calls   map[engine.Account]*gotd.Calls
	stop    context.CancelFunc
	clients map[engine.Account]*gotd.Client
}

// Running is an update loop attached to its scripted server.
type Running struct {
	*gotd.Updates
	srv *Server
}

// Stop detaches from the server and ends the loop cleanly.
func (r *Running) Stop() error {
	r.srv.Attach(nil)
	return r.Updates.Stop()
}

// Wait returns when the loop has ended by itself.
func (r *Running) Wait() error {
	err := r.Updates.Wait()
	r.srv.Attach(nil)
	return err
}

// Start runs the account's update loop, as a process start does.
func (l *Lane) Start(ctx context.Context, a engine.Account, opt gotd.RunOptions) (*Running, error) {
	u, err := l.clients[a].StartUpdates(ctx, l.Mirror, opt)
	if err != nil {
		return nil, err
	}
	srv := l.Servers[a]
	srv.Attach(func(upd tg.UpdatesClass) { _ = u.Handle(ctx, upd) })
	return &Running{Updates: u, srv: srv}, nil
}

// Close stops the guards and releases the database.
func (l *Lane) Close() {
	l.stop()
	_ = l.DB.Close()
}

// Open builds the lane on the database at path. Opening the same path again
// models a process restart against the same servers only if the caller keeps
// the Servers; a fresh Open starts new ones.
func Open(f *fixture.Fixture, path string) (*Lane, error) {
	db, err := sqlite.Open(path)
	if err != nil {
		return nil, err
	}
	l := &Lane{
		Servers: map[engine.Account]*Server{}, UserIDs: map[engine.Account]int64{},
		Store: state.New(db), Mirror: mirror.New(db), DB: db,
		clients: map[engine.Account]*gotd.Client{}, Calls: map[engine.Account]*gotd.Calls{},
	}
	var running context.Context
	running, l.stop = context.WithCancel(context.Background())
	seen := map[engine.Account]bool{}
	var accounts []engine.Account
	for _, m := range f.Messages {
		if a := (engine.Account{Tenant: m.Tenant, User: m.Account}); !seen[a] {
			seen[a] = true
			accounts = append(accounts, a)
		}
	}
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].String() < accounts[j].String() })
	var clients []*gotd.Client
	for i, a := range accounts {
		srv := New(f, a)
		l.Servers[a], l.UserIDs[a] = srv, int64(i+1)
		limits := gotd.DefaultLimits()
		limits.Pacing, limits.PerSecond, limits.ServerRetries = false, 0, 1
		calls := gotd.NewCalls(limits)
		l.Calls[a] = calls
		calls.Start(running)
		c := &gotd.Client{
			Account: a, UserID: int64(i + 1), API: tg.NewClient(calls.Wrap(srv)), Store: l.Store,
			Sources: srv.Sources(), PageSize: f.Limits.PageSize, Chats: chats.New(db, time.Now),
		}
		l.clients[a] = c
		clients = append(clients, c)
	}
	l.Engine = gotd.New(clients...)
	return l, nil
}

// Client returns the adapter's client of one account.
func (l *Lane) Client(a engine.Account) *gotd.Client { return l.clients[a] }

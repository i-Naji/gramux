package app_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
	"github.com/i-Naji/gramux/internal/fixture"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/outbox"
)

// The record of a channel can have been made by the private link of another
// access. A job tells its sources by its own names, folds a forward of a post
// that it holds under them, and reads one channel of two names once.
func TestAJobNamesAChannelAsItWasAsked(t *testing.T) {
	f, err := fixture.Load("../../testdata/fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	l, err := script.Open(f, filepath.Join(t.TempDir(), "service.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	for a := range l.Servers {
		l.Client(a).Sources = nil
	}
	now := func() time.Time { return f.Now }
	w := &world{auth: &accesses{}}
	store, limits := jobs.NewStore(l.DB, now), app.DefaultLimits()
	svc := &app.Service{Jobs: store, Accounts: map[engine.Account]bool{u1: true, u2: true}, Limits: limits, Now: now, Authority: w.auth}
	runner := &jobs.Runner{Store: store, Owner: "w1", Lease: time.Minute, Retry: time.Second, MaxFailures: 5,
		Handler: &app.Worker{Research: l.Engine, Authority: w.auth, Outbox: outbox.New(l.DB, now, 2*time.Minute), Limits: limits, Now: now}}
	run := func(key string, sources ...string) *app.Result {
		t.Helper()
		g := owner
		g.Sources = sources
		job, _, err := svc.Start(w.as(g), g, app.Request{Account: "U1", Question: "q", Sources: sources, Terms: f.QueryTerms, Start: f.Start, End: f.EndExclusive, IdempotencyKey: key})
		if err != nil {
			t.Fatal(err)
		}
		for worked := true; worked; {
			if worked, err = runner.RunOne(ctx); err != nil {
				t.Fatal(err)
			}
		}
		r, err := svc.Result(w.as(g), g, job.ID)
		if err != nil {
			st, _ := svc.Status(w.as(g), g, job.ID)
			t.Fatalf("%v: %+v", err, st)
		}
		return r
	}
	told := func(r *app.Result) (refs, copies []string) {
		for _, x := range r.Findings {
			refs, copies = append(refs, x.Ref), append(copies, x.ForwardedIn...)
			if !strings.HasPrefix(x.Ref, x.Peer+"/") || x.Source != x.Peer {
				t.Errorf("source %s, peer %s, ref %s", x.Source, x.Peer, x.Ref)
			}
		}
		slices.Sort(refs)
		return refs, copies
	}
	want, wantCopies := told(run("first", "@a_channel", "+invB"))
	if len(want) == 0 || len(wantCopies) == 0 {
		t.Fatalf("the fixture has no finding with a copy: %v %v", want, wantCopies)
	}

	p, _, _ := l.Store.Peer(ctx, l.UserIDs[u1], "@a_channel")
	hash, _, _ := l.Store.GetChannelAccessHash(ctx, l.UserIDs[u1], p.ChannelID)
	if _, err := l.DB.Exec(`DELETE FROM peer WHERE name = '@a_channel'`); err != nil {
		t.Fatal(err)
	}
	script.Answer(l.Servers[u1], func(*tg.MessagesCheckChatInviteRequest) (*tg.ChatInviteAlready, error) {
		return &tg.ChatInviteAlready{Chat: &tg.Channel{ID: p.ChannelID, AccessHash: hash, Title: "A", Username: "a_channel", Photo: &tg.ChatPhotoEmpty{}}}, nil
	})
	for _, link := range []string{"+linkOfAnotherAccess", "+myLink"} {
		if _, err := l.Engine.Resolve(ctx, u1, link); err != nil {
			t.Fatal(err)
		}
	}
	if got, copies := told(run("second", "@a_channel", "+invB")); !slices.Equal(got, want) || !slices.Equal(copies, wantCopies) {
		t.Errorf("findings %v with copies %v, want %v and %v", got, copies, want, wantCopies)
	}
	// By two names of one's own it is one channel, under the first.
	if got, _ := told(run("third", "@a_channel", "+invB", "+myLink")); !slices.Equal(got, want) {
		t.Errorf("by two names: %v, want %v", got, want)
	}
}

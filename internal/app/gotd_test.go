package app_test

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
	"github.com/i-Naji/gramux/internal/fixture"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/outbox"
)

// The same worker on the selected engine: gotd's client code against a
// scripted Telegram, with sources named by the owner's references.
func TestTheWorkerRunsOnTheGotdEngine(t *testing.T) {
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
	store, limits := jobs.NewStore(l.DB, now), app.DefaultLimits()
	w := &world{auth: &accesses{}}
	svc := &app.Service{Jobs: store, Accounts: map[engine.Account]bool{u1: true, u2: true}, Limits: limits, Now: now}
	runner := &jobs.Runner{
		Store: store, Owner: "w1", Lease: time.Minute, Retry: time.Second, MaxFailures: 5,
		Handler: &app.Worker{Research: l.Engine, Authority: w.auth, Outbox: outbox.New(l.DB, now, 2*time.Minute), Limits: limits, Now: now},
	}
	job, _, err := svc.Start(w.as(owner), owner, app.Request{
		Account: "U1", Question: f.Question,
		Sources: []string{"@a_channel", "https://t.me/+invB", "+invC"},
		Terms:   f.QueryTerms, Start: f.Start, End: f.EndExclusive,
		Join: true, DeliverTo: app.SavedMessages,
	})
	if err != nil {
		t.Fatal(err)
	}
	for {
		worked, err := runner.RunOne(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !worked {
			break
		}
	}
	got, err := svc.Status(ctx, owner, job.ID)
	if err != nil || got.State != jobs.Done || got.Delivery.State != outbox.Sent {
		t.Fatalf("job %+v %v", got, err)
	}
	r, err := svc.Result(ctx, owner, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"@a_channel/101", "@a_channel/103", "+invB/202", "+invB/203", "+invB/204"}
	if !reflect.DeepEqual(refs(r), want) || r.Status != app.Partial {
		t.Errorf("status %s findings %v, want partial %v", r.Status, refs(r), want)
	}
	if first := r.Findings[0]; !reflect.DeepEqual(first.ForwardedIn, []string{"+invB/201"}) || first.Link != "fixture://T1/U1/A/101" {
		t.Errorf("first finding: %+v", first)
	}
	if c := coverage(r, "+invC"); c.Status != app.Missing || c.Reason != "approval_pending" {
		t.Errorf("C coverage %+v", c)
	}
	if n := l.Servers[u1].SinkSize(); n != 1 {
		t.Errorf("messages in Saved Messages: %d, want 1", n)
	}
	for call := range l.Servers[u1].Calls() {
		if strings.HasSuffix(call, ":D") {
			t.Errorf("Telegram saw %s: a post asked for D, the job did not", call)
		}
	}
}

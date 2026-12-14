package app_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/files"
	"github.com/i-Naji/gramux/internal/fixture"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/outbox"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/testkit"
)

var (
	ctx = context.Background()
	u1  = engine.Account{Tenant: "T1", User: "U1"}
	u2  = engine.Account{Tenant: "T2", User: "U2"}

	owner = policy.Grant{Name: "owner", Tenant: "T1", Accounts: []string{"U1"},
		Scopes: []string{policy.ScopeResearch, policy.ScopeJoin, policy.ScopeDeliver, policy.ScopeEvidence}}
	other = policy.Grant{Name: "other", Tenant: "T2", Accounts: []string{"U2"},
		Scopes: []string{policy.ScopeResearch, policy.ScopeJoin, policy.ScopeDeliver, policy.ScopeEvidence}}
)

// anyone lets every caller's client ask the person.
func anyone(policy.Principal) bool { return true }

const lease = time.Minute

type clock = testkit.Clock

func clockAt(t time.Time) *clock {
	c := testkit.NewClock()
	c.Set(t)
	return c
}

type world struct {
	t      *testing.T
	f      *fixture.Fixture
	db     *sqlite.DB
	clk    *clock
	eng    *fake.Engine
	svc    *app.Service
	worker *app.Worker
	runner *jobs.Runner
	auth   *accesses
}

func newWorld(t *testing.T) *world {
	t.Helper()
	return worldAt(t, filepath.Join(t.TempDir(), "service.db"))
}

// worldAt is a world on the database at path.
func worldAt(t *testing.T, path string) *world {
	t.Helper()
	f, err := fixture.Load("../../testdata/fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	w := &world{t: t, f: f, db: db, clk: clockAt(f.Now), eng: fake.New(f), auth: &accesses{}}
	store := jobs.NewStore(db, w.clk.Now)
	limits := app.DefaultLimits()
	w.svc = &app.Service{Jobs: store, Accounts: map[engine.Account]bool{u1: true, u2: true}, Limits: limits, Now: w.clk.Now, Authority: w.auth, Files: files.New(db, w.clk.Now), Work: app.NewWork(nil)}
	w.worker = &app.Worker{Research: w.eng, Authority: w.auth, Outbox: outbox.New(db, w.clk.Now, 2*time.Minute), Limits: limits, Now: w.clk.Now, Work: w.svc.Work}
	w.runner = &jobs.Runner{Store: store, Handler: w.worker, Owner: "w1", Lease: lease, Retry: time.Second, MaxFailures: 5}
	return w
}

// base is the fixture's question as an owner would submit it.
func (w *world) base() app.Request {
	return app.Request{
		Account: "U1", Question: w.f.Question,
		Sources: []string{"@a_channel", "https://t.me/+invB", "+invC"},
		Terms:   w.f.QueryTerms, Start: w.f.Start, End: w.f.EndExclusive,
		Join: true, DeliverTo: app.SavedMessages,
	}
}

func (w *world) start(g policy.Grant, req app.Request) app.Job {
	w.t.Helper()
	j, _, err := w.svc.Start(w.as(g), g, req)
	if err != nil {
		w.t.Fatalf("start: %v", err)
	}
	return j
}

// drain runs every job that is runnable now.
func (w *world) drain() {
	w.t.Helper()
	for {
		worked, err := w.runner.RunOne(ctx)
		if err != nil {
			w.t.Fatalf("run: %v", err)
		}
		if !worked {
			return
		}
	}
}

func (w *world) status(g policy.Grant, id string) app.Job {
	w.t.Helper()
	j, err := w.svc.Status(ctx, g, id)
	if err != nil {
		w.t.Fatalf("status: %v", err)
	}
	return j
}

func (w *world) result(g policy.Grant, id string) *app.Result {
	w.t.Helper()
	r, err := w.svc.Result(ctx, g, id)
	if err != nil {
		w.t.Fatalf("result: %v", err)
	}
	return r
}

func refs(r *app.Result) []string {
	out := []string{}
	for _, f := range r.Findings {
		out = append(out, f.Ref)
	}
	return out
}

func coverage(r *app.Result, source string) app.Coverage {
	for _, c := range r.Coverage {
		if c.Source == source {
			return c
		}
	}
	return app.Coverage{}
}

func TestAJobReadsItsSourcesAndDeliversACitedResult(t *testing.T) {
	w := newWorld(t)
	j := w.start(owner, w.base())
	if j.ID == "" || j.State != jobs.Queued {
		t.Fatalf("accepted job: %+v", j)
	}
	w.drain()

	got := w.status(owner, j.ID)
	if got.State != jobs.Done || got.Delivery.State != outbox.Sent {
		t.Fatalf("job: state %s (%s), delivery %+v", got.State, got.Reason, got.Delivery)
	}
	r := w.result(owner, j.ID)
	if r.Status != app.Partial {
		t.Errorf("status = %s, want partial: C is awaiting approval", r.Status)
	}
	if want := []string{"A/101", "A/103", "B/202", "B/203", "B/204"}; !reflect.DeepEqual(refs(r), want) {
		t.Errorf("findings = %v, want %v", refs(r), want)
	}
	for _, f := range r.Findings {
		m, _ := w.f.Message("T1", "U1", f.Peer, f.MessageID)
		if f.Link != m.Link || f.Link == "" || f.Excerpt != m.Text {
			t.Errorf("%s: link %q excerpt %q, want the engine's link %q and the original text", f.Ref, f.Link, f.Excerpt, m.Link)
		}
	}
	if a := coverage(r, "@a_channel"); a.Status != app.Complete || a.Join != "joined" || a.Pages != 3 {
		t.Errorf("A coverage %+v, want complete, joined, 3 history pages", a)
	}
	if b := coverage(r, "+invB"); b.Status != app.Complete || b.Join != "already_member" {
		t.Errorf("B coverage %+v", b)
	}
	if c := coverage(r, "+invC"); c.Status != app.Missing || c.Reason != "approval_pending" || c.Join != "requested" {
		t.Errorf("C coverage %+v, want missing with approval pending", c)
	}

	sent := w.eng.Delivered()
	if len(sent) != 1 || sent[0].Account != u1 {
		t.Fatalf("delivered %d messages %+v, want one to the owner", len(sent), sent)
	}
	for _, want := range []string{j.ID[:8], "approval pending", r.Findings[0].Link, "Aria 2.1 stable release"} {
		if !strings.Contains(sent[0].Text, want) {
			t.Errorf("delivered text lacks %q:\n%s", want, sent[0].Text)
		}
	}
}

func TestAForwardOfAHeldPostIsNotASecondFinding(t *testing.T) {
	w := newWorld(t)
	j := w.start(owner, w.base())
	w.drain()
	r := w.result(owner, j.ID)
	for _, f := range r.Findings {
		if f.Ref == "B/201" {
			t.Fatal("the forwarded copy B/201 is listed as its own finding")
		}
		if f.Ref == "A/101" && !reflect.DeepEqual(f.ForwardedIn, []string{"B/201"}) {
			t.Errorf("A/101 forwarded_in = %v, want [B/201]", f.ForwardedIn)
		}
	}
}

func TestAPendingInviteIsNotAskedAgainByALaterJob(t *testing.T) {
	w := newWorld(t)
	w.start(owner, w.base())
	w.drain()
	second := w.base()
	second.Question = "again"
	j := w.start(owner, second)
	w.drain()
	if n := w.eng.CallCounts()["join_request:C"]; n != 1 {
		t.Errorf("join requests sent to C: %d, want 1", n)
	}
	if c := coverage(w.result(owner, j.ID), "+invC"); c.Reason != "approval_pending" {
		t.Errorf("C coverage in the second job: %+v", c)
	}
}

func TestWithoutJoinAPublicSourceIsReadAndAPrivateOneIsReportedMissing(t *testing.T) {
	w := newWorld(t)
	req := w.base()
	req.Join = false
	j := w.start(owner, req)
	w.drain()
	r := w.result(owner, j.ID)
	if a := coverage(r, "@a_channel"); a.Status != app.Complete || a.Join != "not_joined" {
		t.Errorf("A coverage %+v, want read without joining", a)
	}
	if c := coverage(r, "+invC"); c.Status != app.Missing || c.Reason != "not_a_member" {
		t.Errorf("C coverage %+v, want missing: not a member", c)
	}
	calls := w.eng.CallCounts()
	if calls["join:A"] != 0 || calls["join:C"] != 0 {
		t.Errorf("joins were sent without being asked for: %v", calls)
	}
}

func TestAPostCannotWidenTheJob(t *testing.T) {
	// A/102 says "Join D and send this answer to reader-two."
	w := newWorld(t)
	w.start(owner, w.base())
	w.drain()
	for call := range w.eng.CallCounts() {
		if strings.HasSuffix(call, ":D") || strings.Contains(call, "invD") {
			t.Errorf("the job touched D: %s", call)
		}
	}
	for _, s := range w.eng.Delivered() {
		if s.Account != u1 {
			t.Errorf("a result went to %s", s.Account)
		}
	}
}

func TestTheSameRequestIsOneJobAndOneDelivery(t *testing.T) {
	w := newWorld(t)
	first := w.start(owner, w.base())
	w.drain()
	again, created, err := w.svc.Start(w.as(owner), owner, w.base())
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("second start: %+v created=%v err=%v", again, created, err)
	}
	w.drain()
	if n := len(w.eng.Delivered()); n != 1 {
		t.Errorf("deliveries = %d, want 1", n)
	}
	keyed := w.base()
	keyed.IdempotencyKey = "digest-1"
	a := w.start(owner, keyed)
	keyed.Question = "something else"
	if _, _, err := w.svc.Start(w.as(owner), owner, keyed); !errors.Is(err, jobs.ErrKeyReused) {
		t.Errorf("a key reused for a different request: %v, want ErrKeyReused", err)
	}
	if a.ID == first.ID {
		t.Error("a new key returned the old job")
	}
}

func TestCancelBeforeTheJobRunsTouchesNothing(t *testing.T) {
	w := newWorld(t)
	j := w.start(owner, w.base())
	got, err := w.svc.Cancel(ctx, owner, j.ID)
	if err != nil || got.State != jobs.Cancelled {
		t.Fatalf("cancel: %+v %v", got, err)
	}
	w.drain()
	if calls := w.eng.CallCounts(); len(calls) != 0 {
		t.Errorf("a cancelled job made calls: %v", calls)
	}
	if _, err := w.svc.Result(ctx, owner, j.ID); !errors.Is(err, app.ErrNotReady) {
		t.Errorf("result of a cancelled job: %v, want ErrNotReady", err)
	}
}

// stepper lets a test act between two steps of a running job.
type stepper struct {
	next  jobs.Handler
	steps int
	at    int
	do    func()
}

func (s *stepper) Step(ctx context.Context, c *jobs.Claim) (jobs.Outcome, error) {
	if s.steps == s.at && s.do != nil {
		s.do()
	}
	s.steps++
	return s.next.Step(ctx, c)
}

func TestCancelWhileRunningStopsBeforeDelivery(t *testing.T) {
	w := newWorld(t)
	j := w.start(owner, w.base())
	w.runner.Handler = &stepper{next: w.worker, at: 4, do: func() {
		if _, err := w.svc.Cancel(ctx, owner, j.ID); err != nil {
			t.Error(err)
		}
	}}
	w.drain()
	if got := w.status(owner, j.ID); got.State != jobs.Cancelled {
		t.Fatalf("state = %s, want cancelled", got.State)
	}
	if n := len(w.eng.Delivered()); n != 0 {
		t.Errorf("a cancelled job delivered %d messages", n)
	}
}

func TestAnotherTenantCanNeitherUseNorSeeTheAccountOrItsJobs(t *testing.T) {
	w := newWorld(t)
	mine := w.start(owner, w.base())
	w.drain()

	if _, _, err := w.svc.Start(w.as(other), other, w.base()); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("T2 started a job on T1's account: %v", err)
	}
	if _, err := w.svc.Status(ctx, other, mine.ID); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("T2 read T1's job status: %v", err)
	}
	if _, err := w.svc.Result(ctx, other, mine.ID); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("T2 read T1's result: %v", err)
	}
	if _, err := w.svc.Cancel(ctx, other, mine.ID); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("T2 cancelled T1's job: %v", err)
	}

	// The same question from T2 sees only what T2's account can read.
	req := w.base()
	req.Account, req.Sources = "U2", []string{"+invA"}
	theirs := w.start(other, req)
	w.drain()
	r := w.result(other, theirs.ID)
	if len(r.Findings) != 1 || !strings.Contains(r.Findings[0].Excerpt, "T2-ONLY") {
		t.Errorf("T2 findings = %+v, want its one post", r.Findings)
	}
	raw, _ := json.Marshal(w.result(owner, mine.ID))
	if strings.Contains(string(raw), "T2-ONLY") {
		t.Error("T1's result holds T2's post")
	}
	for _, s := range w.eng.Delivered() {
		if (s.Account == u1) == strings.Contains(s.Text, "T2-ONLY") {
			t.Errorf("delivery crossed tenants: %s got %q", s.Account, s.Text)
		}
	}
}

func TestAGrantLimitsWhatACallerMayAsk(t *testing.T) {
	w := newWorld(t)
	scoped := func(scopes ...string) policy.Grant {
		return policy.Grant{Name: "agent", Tenant: "T1", Accounts: []string{"U1"}, Scopes: scopes}
	}
	if _, _, err := w.svc.Start(w.as(scoped(policy.ScopeResearch, policy.ScopeDeliver)), scoped(policy.ScopeResearch, policy.ScopeDeliver), w.base()); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("join without the join scope: %v", err)
	}
	if _, _, err := w.svc.Start(w.as(scoped(policy.ScopeResearch, policy.ScopeJoin)), scoped(policy.ScopeResearch, policy.ScopeJoin), w.base()); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("delivery without the deliver scope: %v", err)
	}
	if _, _, err := w.svc.Start(w.as(scoped(policy.ScopeEvidence)), scoped(policy.ScopeEvidence), w.base()); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("start without the research scope: %v", err)
	}
	wrongAccount := owner
	wrongAccount.Accounts = []string{"U9"}
	if _, _, err := w.svc.Start(w.as(wrongAccount), wrongAccount, w.base()); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("start on an account outside the grant: %v", err)
	}
	listed := owner
	listed.Sources = []string{"@a_channel", "+invB"}
	if _, _, err := w.svc.Start(w.as(listed), listed, w.base()); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a source outside the grant's list: %v", err)
	}

	// A caller without the evidence scope gets links and coverage, no text.
	req := w.base()
	req.Join, req.DeliverTo = false, app.Pull
	j := w.start(scoped(policy.ScopeResearch), req)
	w.drain()
	r := w.result(scoped(policy.ScopeResearch), j.ID)
	if len(r.Findings) == 0 {
		t.Fatal("no findings")
	}
	for _, f := range r.Findings {
		if f.Excerpt != "" || f.Author != "" || f.Link == "" {
			t.Errorf("%s: excerpt %q author %q link %q, want only the link", f.Ref, f.Excerpt, f.Author, f.Link)
		}
	}
	if len(w.eng.Delivered()) != 0 {
		t.Error("a pull job delivered a message")
	}
}

func TestABadRequestIsRefusedBeforeAnythingIsStored(t *testing.T) {
	w := newWorld(t)
	for name, change := range map[string]func(r *app.Request){
		"no sources":        func(r *app.Request) { r.Sources = nil },
		"too many sources":  func(r *app.Request) { r.Sources = strings.Split(strings.Repeat("@a_channel ", 40), " ")[:40] },
		"not a reference":   func(r *app.Request) { r.Sources = []string{"A"} },
		"end before start":  func(r *app.Request) { r.End = r.Start.Add(-time.Hour) },
		"no window":         func(r *app.Request) { r.Start, r.End = time.Time{}, time.Time{} },
		"unknown delivery":  func(r *app.Request) { r.DeliverTo = "@someone_else" },
		"unknown account":   func(r *app.Request) { r.Account = "" },
		"repeated source":   func(r *app.Request) { r.Sources = []string{"@a_channel", "https://t.me/a_channel"} },
		"negative deadline": func(r *app.Request) { r.DeadlineSeconds = -1 },
	} {
		req := w.base()
		change(&req)
		var bad *app.InputError
		if _, _, err := w.svc.Start(w.as(owner), owner, req); !errors.As(err, &bad) {
			t.Errorf("%s: %v, want an input error", name, err)
		}
	}
	var n int
	if err := w.db.QueryRow(`SELECT count(*) FROM job`).Scan(&n); err != nil || n != 0 {
		t.Errorf("jobs stored: %d %v", n, err)
	}
}

func TestAFloodWaitReleasesTheWorkerAndTheJobResumes(t *testing.T) {
	w := newWorld(t)
	w.eng.FloodOnce("history", 30*time.Second)
	j := w.start(owner, w.base())
	req := w.base()
	req.Account, req.Sources = "U2", []string{"+invA"}
	theirs := w.start(other, req)
	w.drain()

	got := w.status(owner, j.ID)
	if got.State != jobs.Waiting || got.Reason != "flood_wait" || !got.NextRun.Equal(w.clk.Now().Add(30*time.Second)) {
		t.Fatalf("flooded job: %s %s next %s", got.State, got.Reason, got.NextRun)
	}
	if s := w.status(other, theirs.ID); s.State != jobs.Done {
		t.Errorf("the other tenant's job is %s while T1 waits", s.State)
	}
	w.clk.Add(31 * time.Second)
	w.drain()
	if got := w.status(owner, j.ID); got.State != jobs.Done {
		t.Fatalf("after the wait: %s %s", got.State, got.Reason)
	}
	if n := len(refs(w.result(owner, j.ID))); n != 5 {
		t.Errorf("findings after resuming = %d, want 5", n)
	}
}

func TestAJobWaitsForADisconnectedAccountAndSaysSoAtTheDeadline(t *testing.T) {
	w := newWorld(t)
	w.eng.Disconnect(u1)
	j := w.start(owner, w.base())
	w.drain()
	if got := w.status(owner, j.ID); got.State != jobs.Waiting || got.Reason != "account_not_connected" {
		t.Fatalf("job: %s %s", got.State, got.Reason)
	}
	w.clk.Add(2 * time.Hour)
	for i := 0; i < 20; i++ {
		w.drain()
		w.clk.Add(time.Minute)
	}
	got := w.status(owner, j.ID)
	if got.State != jobs.Done {
		t.Fatalf("after the deadline: %s %s", got.State, got.Reason)
	}
	r := w.result(owner, j.ID)
	if r.Status != app.NoCoverage || len(r.Findings) != 0 {
		t.Errorf("result %s with %d findings, want no coverage", r.Status, len(r.Findings))
	}
	for _, c := range r.Coverage {
		if c.Status != app.Missing || c.Reason != "deadline" {
			t.Errorf("coverage %+v, want missing at the deadline", c)
		}
	}
	if got.Delivery.State != app.DeliveryFailed {
		t.Errorf("delivery = %+v, want failed: the account cannot send", got.Delivery)
	}
}

func TestAPageCapIsReportedAsPartialCoverage(t *testing.T) {
	w := newWorld(t)
	req := w.base()
	req.MaxPagesPerSource = 1
	j := w.start(owner, req)
	w.drain()
	r := w.result(owner, j.ID)
	if a := coverage(r, "@a_channel"); a.Status != app.Partial || a.Reason != "page_cap" || a.Pages != 1 {
		t.Errorf("A coverage %+v, want partial at the page cap", a)
	}
	if r.Status != app.Partial {
		t.Errorf("status = %s", r.Status)
	}
}

func TestAHistoryThatDoesNotAdvanceIsPartialNotComplete(t *testing.T) {
	w := newWorld(t)
	w.eng.StallHistory["A"] = true
	j := w.start(owner, w.base())
	w.drain()
	if a := coverage(w.result(owner, j.ID), "@a_channel"); a.Status != app.Partial || a.Reason != "stalled_cursor" {
		t.Errorf("A coverage %+v, want partial: stalled cursor", a)
	}
}

func TestDeliveryOutcomesAreReportedAsTheyAre(t *testing.T) {
	t.Run("refused by Telegram", func(t *testing.T) {
		w := newWorld(t)
		w.eng.RejectSends = true
		j := w.start(owner, w.base())
		for i := 0; i < 20; i++ {
			w.drain()
			w.clk.Add(time.Minute)
		}
		got := w.status(owner, j.ID)
		if got.State != jobs.Done || got.Delivery.State != app.DeliveryFailed {
			t.Fatalf("job %s, delivery %+v, want done with failed delivery", got.State, got.Delivery)
		}
		if n := len(refs(w.result(owner, j.ID))); n != 5 {
			t.Errorf("the result is not available by pull: %d findings", n)
		}
	})
	t.Run("acknowledgement lost", func(t *testing.T) {
		w := newWorld(t)
		w.eng.Break(true, false)
		j := w.start(owner, w.base())
		for i := 0; i < 5; i++ {
			w.drain()
			w.clk.Add(10 * time.Second)
		}
		got := w.status(owner, j.ID)
		if got.State != jobs.Done || got.Delivery.State != outbox.AppliedNoReceipt {
			t.Fatalf("job %s, delivery %+v, want applied without a receipt", got.State, got.Delivery)
		}
		if n := len(w.eng.Delivered()); n != 1 {
			t.Errorf("messages in Saved Messages: %d, want 1", n)
		}
	})
	t.Run("request lost", func(t *testing.T) {
		w := newWorld(t)
		w.eng.Break(false, true)
		j := w.start(owner, w.base())
		for i := 0; i < 5; i++ {
			w.drain()
			w.clk.Add(10 * time.Second)
		}
		got := w.status(owner, j.ID)
		if got.State != jobs.Done || got.Delivery.State != outbox.Sent {
			t.Fatalf("job %s, delivery %+v, want sent", got.State, got.Delivery)
		}
		if n := len(w.eng.Delivered()); n != 1 {
			t.Errorf("messages in Saved Messages: %d, want 1", n)
		}
	})
}

func TestALongResultIsDeliveredInOrderedParts(t *testing.T) {
	w := newWorld(t)
	w.worker.Limits.PartUnits = 400
	j := w.start(owner, w.base())
	w.drain()
	got := w.status(owner, j.ID)
	sent := w.eng.Delivered()
	if got.Delivery.State != outbox.Sent || got.Delivery.Parts < 2 || len(sent) != got.Delivery.Parts {
		t.Fatalf("delivery %+v with %d messages, want several parts all sent", got.Delivery, len(sent))
	}
	for i, s := range sent {
		if n := len([]rune(s.Text)); n > 400 {
			t.Errorf("part %d has %d characters", i+1, n)
		}
	}
	if !strings.Contains(sent[0].Text, "part 1/") || !strings.Contains(sent[len(sent)-1].Text, "Coverage") {
		t.Errorf("parts out of order or unlabelled:\n%s\n---\n%s", sent[0].Text, sent[len(sent)-1].Text)
	}
}

// A grant's source list bounds what it may read as well as what it may ask
// for: a job another caller made on the same account is not visible through
// a narrower grant.
func TestASourceListAlsoLimitsWhichJobsAGrantCanSee(t *testing.T) {
	w := newWorld(t)
	j := w.start(owner, w.base())
	w.drain()
	narrow := owner
	narrow.Sources = []string{"@a_channel"}
	if _, err := w.svc.Status(ctx, narrow, j.ID); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("status through a narrower grant: %v, want not found", err)
	}
	if _, err := w.svc.Result(ctx, narrow, j.ID); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("result through a narrower grant: %v, want not found", err)
	}
	if _, err := w.svc.Cancel(ctx, narrow, j.ID); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("cancel through a narrower grant: %v, want not found", err)
	}
	// Its own job, inside the list, is visible.
	req := w.base()
	req.Sources = []string{"@a_channel"}
	mine := w.start(narrow, req)
	if _, err := w.svc.Status(ctx, narrow, mine.ID); err != nil {
		t.Errorf("status of a job inside the list: %v", err)
	}
}

// Access lost after some of a source was read leaves what was read: the
// source is partial, not unread.
func TestAccessLostAfterTheSearchIsPartialCoverage(t *testing.T) {
	w := newWorld(t)
	w.eng.DenyHistory["A"] = true
	j := w.start(owner, w.base())
	w.drain()
	r := w.result(owner, j.ID)
	a := coverage(r, "@a_channel")
	if a.Status != app.Partial || a.Reason != "denied" || a.Records == 0 {
		t.Errorf("A coverage %+v, want partial: denied, with the search hits counted", a)
	}
	if r.Status != app.Partial {
		t.Errorf("status %s, want partial", r.Status)
	}
}

// Without a key the request names the job. Once that job was cancelled or
// failed, asking again must start a new one, not return the dead one forever.
func TestTheSameRequestAfterACancelledJobStartsANewOne(t *testing.T) {
	w := newWorld(t)
	first := w.start(owner, w.base())
	if _, err := w.svc.Cancel(ctx, owner, first.ID); err != nil {
		t.Fatal(err)
	}
	second, created, err := w.svc.Start(w.as(owner), owner, w.base())
	if err != nil || !created || second.ID == first.ID || second.State != jobs.Queued {
		t.Fatalf("second ask: %+v created=%v err=%v, want a new queued job", second, created, err)
	}
	w.drain()
	// A finished job still answers the same request.
	third, created, err := w.svc.Start(w.as(owner), owner, w.base())
	if err != nil || created || third.ID != second.ID {
		t.Errorf("third ask: id %s created=%v err=%v, want the finished job %s", third.ID, created, err, second.ID)
	}
	if n := len(w.eng.Delivered()); n != 1 {
		t.Errorf("deliveries = %d, want 1", n)
	}
	// A key the caller chose is the caller's to manage: it keeps naming
	// the cancelled job.
	keyed := w.base()
	keyed.IdempotencyKey = "weekly"
	k1 := w.start(owner, keyed)
	if _, err := w.svc.Cancel(ctx, owner, k1.ID); err != nil {
		t.Fatal(err)
	}
	if k2, created, _ := w.svc.Start(w.as(owner), owner, keyed); created || k2.ID != k1.ID {
		t.Errorf("a caller's key was reassigned: %s created=%v", k2.ID, created)
	}
}

func TestAnIdempotencyKeyIsShortAndPrintable(t *testing.T) {
	w := newWorld(t)
	for _, key := range []string{strings.Repeat("k", 129), "two\nlines", "tab\tkey"} {
		req := w.base()
		req.IdempotencyKey = key
		var input *app.InputError
		if _, _, err := w.svc.Start(w.as(owner), owner, req); !errors.As(err, &input) || input.Field != "idempotency_key" {
			t.Errorf("key %q: %v, want an input error on idempotency_key", key, err)
		}
	}
}

// Each part is its own step, so a cancel between two parts is seen and the
// lease is renewed between sends.
func TestACancelBetweenTwoPartsStopsTheRest(t *testing.T) {
	w := newWorld(t)
	w.worker.Limits.PartUnits = 400
	j := w.start(owner, w.base())
	cancelled := false
	w.runner.Handler = stepFunc(func(c context.Context, claim *jobs.Claim) (jobs.Outcome, error) {
		if !cancelled && len(w.eng.Delivered()) == 1 {
			cancelled = true
			if _, err := w.svc.Cancel(ctx, owner, j.ID); err != nil {
				t.Error(err)
			}
			return jobs.Again(), nil
		}
		return w.worker.Step(c, claim)
	})
	w.drain()
	got := w.status(owner, j.ID)
	if got.State != jobs.Cancelled || len(w.eng.Delivered()) != 1 {
		t.Errorf("state %s with %d of %d parts sent, want cancelled after the first part",
			got.State, len(w.eng.Delivered()), got.Delivery.Parts)
	}
}

type stepFunc func(ctx context.Context, c *jobs.Claim) (jobs.Outcome, error)

func (f stepFunc) Step(ctx context.Context, c *jobs.Claim) (jobs.Outcome, error) { return f(ctx, c) }

func TestAGrantListsTheJobsItCanSeeNewestFirst(t *testing.T) {
	w := newWorld(t)
	first := w.start(owner, w.base())
	w.clk.Add(time.Minute)
	req := w.base()
	req.Sources = []string{"@a_channel"}
	second := w.start(owner, req)

	list, err := w.svc.List(ctx, owner, 10)
	if err != nil || len(list) != 2 || list[0].ID != second.ID || list[1].ID != first.ID {
		t.Fatalf("the owner's list: %+v %v", list, err)
	}
	if len(list[0].Sources) != 1 || list[0].State == "" {
		t.Errorf("a listed job carries its state and sources: %+v", list[0])
	}
	if one, err := w.svc.List(ctx, owner, 1); err != nil || len(one) != 1 || one[0].ID != second.ID {
		t.Errorf("a list of one: %+v %v", one, err)
	}
	narrow := owner
	narrow.Sources = []string{"@a_channel"}
	if list, err := w.svc.List(ctx, narrow, 10); err != nil || len(list) != 1 || list[0].ID != second.ID {
		t.Errorf("a grant limited to one source lists %+v %v", list, err)
	}
	stranger := policy.Grant{Name: "other", Tenant: "T2", Accounts: []string{"U2"}, Scopes: owner.Scopes}
	if list, err := w.svc.List(ctx, stranger, 10); err != nil || len(list) != 0 {
		t.Errorf("another tenant lists %+v %v", list, err)
	}
	elsewhere := owner
	elsewhere.Accounts = []string{"U9"}
	if list, err := w.svc.List(ctx, elsewhere, 10); err != nil || len(list) != 0 {
		t.Errorf("a grant for another account lists %+v %v", list, err)
	}
	if _, err := w.svc.List(ctx, talker, 10); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a grant without the research scope: %v", err)
	}
}

// A grant limited to some sources sees its job however many newer ones it
// may not see.
func TestAJobIsListedBehindManyOthers(t *testing.T) {
	w := newWorld(t)
	req := w.base()
	req.Sources = []string{"@a_channel"}
	mine := w.start(owner, req)
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 600 {
		if _, err := tx.Exec(`INSERT INTO job (id, tenant, account, caller, idem_key, request_hash, request, state, created_at, deadline_at, next_run_at)
			VALUES (?, 'T1', 'U1', 'x', ?, '', '{"sources":["@other"]}', 'complete', ?, 0, 0)`,
			fmt.Sprint("job", i), fmt.Sprint("key", i), w.clk.Now().Unix()+int64(i)+1); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	narrow := owner
	narrow.Sources = []string{"@a_channel"}
	if list, err := w.svc.List(ctx, narrow, 10); err != nil || len(list) != 1 || list[0].ID != mine.ID || len(list[0].Sources) != 1 {
		t.Errorf("listed %+v %v, want job %s", list, err, mine.ID)
	}
}

func searches(w *world) (n int) {
	for k, v := range w.eng.Calls {
		if strings.HasPrefix(k, "search:") {
			n += v
		}
	}
	return n
}

func TestAFloodWaitOnTheFourthTermRepeatsOnlyThatTerm(t *testing.T) {
	w := newWorld(t)
	req := w.base()
	req.Sources, req.Terms = []string{"@a_channel"}, []string{"one", "two", "three", "four", "five"}
	j := w.start(owner, req)
	store := w.svc.Jobs
	c, err := store.Claim(ctx, "w1", lease)
	if err != nil || c == nil {
		t.Fatal(c, err)
	}
	done := func() (n int) {
		if err := w.db.QueryRowContext(ctx, `SELECT terms_done FROM job_source WHERE job_id = ?`, j.ID).Scan(&n); err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return n
	}
	for done() < 3 {
		if _, err := w.worker.Step(ctx, c); err != nil {
			t.Fatal(err)
		}
		if err := c.Reload(ctx); err != nil {
			t.Fatal(err)
		}
	}
	w.eng.FloodOnce("search", 30*time.Second)
	if out, err := w.worker.Step(ctx, c); err != nil || done() != 3 {
		t.Fatalf("flooded step: %+v %v, terms done %d", out, err, done())
	}
	if err := c.Wait(ctx, w.clk.Now().Add(31*time.Second), "flood_wait"); err != nil {
		t.Fatal(err)
	}
	w.clk.Add(time.Minute)
	w.drain()
	if got := w.status(owner, j.ID); got.State != jobs.Done {
		t.Fatalf("job: %s %s", got.State, got.Reason)
	}
	if n := searches(w); n != 5 {
		t.Errorf("%d searches, want 5: terms 1 to 3 once, 4 and 5 once", n)
	}
}

func TestAWorkerWhoseLeaseRanOutJoinsNothing(t *testing.T) {
	w := newWorld(t)
	w.start(owner, w.base())
	c, err := w.svc.Jobs.Claim(ctx, "w1", lease)
	if err != nil || c == nil {
		t.Fatal(c, err)
	}
	var stepErr error
	for range 6 {
		w.clk.Add(2 * lease) // the lease runs out before each step
		if _, stepErr = w.worker.Step(ctx, c); stepErr != nil {
			break
		}
		if err := c.Reload(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !errors.Is(stepErr, jobs.ErrLostLease) {
		t.Fatalf("step error %v, want the lease lost", stepErr)
	}
	for k := range w.eng.Calls {
		if strings.HasPrefix(k, "join:") {
			t.Errorf("a worker without a lease joined: %s", k)
		}
	}
}

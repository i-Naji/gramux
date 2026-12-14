package app_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/audit"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/policy"
)

// managed answers management operations as a test says.
type managed struct {
	*fake.Engine
	ops []string
	do  func(n int, op engine.AdminOp) (engine.AdminResult, error)
}

func (m *managed) Admin(_ context.Context, _ engine.Account, op engine.AdminOp) (engine.AdminResult, error) {
	m.ops = append(m.ops, op.Op)
	return m.do(len(m.ops), op)
}

// Whoever makes a group, or anything else that would be there twice, is told
// when nobody knows whether it is there.
func TestACreationWithoutAnAnswerIsUncertain(t *testing.T) {
	for _, op := range []engine.AdminOp{{Op: "group_create", Kind: "supergroup", Title: "x"}, {Op: "topic_create", Chat: "chat:601", Title: "x"},
		{Op: "folder_create", Title: "x", Chats: []string{"user:501"}}, {Op: "invite_create", Chat: "chat:601"}, {Op: "sticker_send", Chat: "chat:601", Set: "s"},
		{Op: "story_post", Data: "eA==", Name: "a.jpg"}} {
		w := sendWorld(t)
		m := &managed{Engine: w.eng, do: func(int, engine.AdminOp) (engine.AdminResult, error) { return engine.AdminResult{}, errReset }}
		w.svc.Chats = m
		res, err := w.svc.Admin(w.as(admin), admin, "U1", op)
		if err != nil || res.State != "uncertain" || !strings.Contains(res.Note, "look") || len(m.ops) != 1 {
			t.Errorf("%s: %+v %v, %d requests", op.Op, res, err, len(m.ops))
		}
		m.do = func(int, engine.AdminOp) (engine.AdminResult, error) {
			return engine.AdminResult{}, &engine.Refusal{Kind: engine.ErrDenied, Reason: "CHAT_ADMIN_REQUIRED"}
		}
		if res, err := w.svc.Admin(w.as(admin), admin, "U1", op); app.Code(err) != "denied" {
			t.Errorf("%s refused: %+v %v", op.Op, res, err)
		}
	}
}

var stillBanned = &engine.PartlyDone{Done: []string{"banned"}, Left: "not yet unbanned", Err: errReset}

func kickWorld(t *testing.T, unban func(n int) error) (*world, *managed) {
	w := sendWorld(t)
	w.svc.Audit = audit.New(w.db, w.clk.Now)
	m := &managed{Engine: w.eng}
	m.do = func(n int, op engine.AdminOp) (engine.AdminResult, error) {
		if op.Op == "kick" {
			return engine.AdminResult{}, stillBanned
		}
		return engine.AdminResult{Done: op.Op}, unban(n - 1)
	}
	w.svc.Chats = m
	return w, m
}

var kick = engine.AdminOp{Op: "kick", Chat: "chat:601", User: "user:502"}

// A kick is a ban and its end. The end is tried again for a minute.
func TestAKickThatStoppedHalfWayIsFinished(t *testing.T) {
	waited := time.Duration(0)
	w, m := kickWorld(t, func(n int) error { return map[bool]error{true: errReset}[n < 3] })
	w.svc.Pause = func(_ context.Context, d time.Duration) error { waited += d; return nil }
	res, err := w.svc.Admin(w.as(admin), admin, "U1", kick)
	if err != nil || res.State != "done" || strings.Join(m.ops, " ") != "kick unban unban unban" || waited > time.Minute {
		t.Errorf("%+v %v, asked %v in %v", res, err, m.ops, waited)
	}

	waited = 0
	w, m = kickWorld(t, func(int) error { return engine.FloodWait{Wait: 3 * time.Second} })
	w.svc.Pause = func(_ context.Context, d time.Duration) error { waited += d; return nil }
	res, err = w.svc.Admin(w.as(admin), admin, "U1", kick)
	if err != nil || res.State != "partly_done" || len(res.Steps) != 1 || !strings.Contains(res.Note, "banned, not yet unbanned") || waited > time.Minute || len(m.ops) < 4 {
		t.Errorf("%+v %v, asked %d times in %v", res, err, len(m.ops), waited)
	}
	list, err := w.svc.Audit.List(ctx, audit.Query{})
	if err != nil || len(list) != 1 || list[0].Outcome != "partly_done" || !strings.Contains(list[0].Reason, "not yet unbanned") {
		t.Errorf("the audit log: %+v %v", list, err)
	}
}

func TestAKickIsNotFinishedForAnAccessThatEndedNorByAServiceThatStops(t *testing.T) {
	w, m := kickWorld(t, func(int) error { return errReset })
	w.svc.Pause = func(context.Context, time.Duration) error {
		w.auth.revoke("t:" + policy.GrantDigest(admin))
		return nil
	}
	if res, err := w.svc.Admin(w.as(admin), admin, "U1", kick); err != nil || res.State != "partly_done" || len(m.ops) != 1 {
		t.Errorf("revoked: %+v %v, asked %v", res, err, m.ops)
	}
	w, _ = kickWorld(t, func(int) error { return errReset })
	stopped := make(chan error, 1)
	time.AfterFunc(20*time.Millisecond, func() { stopped <- w.svc.Work.Stop(ctx) })
	began := time.Now()
	if res, err := w.svc.Admin(w.as(admin), admin, "U1", kick); err != nil || res.State != "partly_done" || time.Since(began) > 10*time.Second {
		t.Errorf("stopped: %+v %v after %v", res, err, time.Since(began))
	}
	// A caller that goes away leaves nobody banned.
	w, m = kickWorld(t, func(int) error { return nil })
	caller, leave := context.WithCancel(w.as(admin))
	do := m.do
	m.do = func(n int, op engine.AdminOp) (engine.AdminResult, error) { leave(); return do(n, op) }
	w.svc.Pause = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	if res, err := w.svc.Admin(caller, admin, "U1", kick); err != nil || res.State != "done" {
		t.Errorf("the caller left: %+v %v", res, err)
	}
}

// The card of an approved operation tells the same.
func TestTheCardTellsWhatWasDoneOfAnOperation(t *testing.T) {
	for name, c := range map[string]struct {
		op    engine.AdminOp
		err   error
		state string
		card  string
	}{
		"partly":    {engine.AdminOp{Op: "edit", Chat: "chat:601", Title: "t", About: "a"}, &engine.PartlyDone{Done: []string{"title changed"}, Left: "about not changed", Err: errReset}, approval.PartlyDone, "title changed, about not changed"},
		"uncertain": {engine.AdminOp{Op: "group_create", Kind: "supergroup", Title: "x"}, errReset, approval.Uncertain, "uncertain"},
	} {
		w, f, _ := approvalWorld(t)
		g := admin
		g.Approve = []string{"admin"}
		w.svc.Chats = &managed{Engine: w.eng, do: func(int, engine.AdminOp) (engine.AdminResult, error) { return engine.AdminResult{}, c.err }}
		res, err := w.svc.Admin(w.as(g), g, "U1", c.op)
		if err != nil {
			t.Fatal(err)
		}
		w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
		if r, _ := w.svc.Approvals.Get(ctx, res.ApprovalID); r.State != c.state || !strings.Contains(f.editText, c.card) || strings.Contains(f.editText, "and done") {
			t.Errorf("%s: %s, the card %q", name, r.State, f.editText)
		}
	}
}

var joiner = policy.Grant{Name: "joiner", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeJoin}}

func TestAnUncertainJoinIsRepeatedOnlyWhenAsked(t *testing.T) {
	w := newWorld(t)
	w.svc.Research = w.eng
	w.eng.LoseNextJoin()
	for range 2 {
		res, err := w.svc.Join(w.as(joiner), joiner, "U1", "+invC", false)
		if err != nil || res.State != "uncertain" || !strings.Contains(res.Note, "again") || w.eng.Calls["join:C"] != 1 {
			t.Errorf("%+v %v, %d requests", res, err, w.eng.Calls["join:C"])
		}
	}
	if res, err := w.svc.Join(w.as(joiner), joiner, "U1", "+invC", true); err != nil || res.State != "requested" || w.eng.Calls["join:C"] != 2 {
		t.Errorf("asked again: %+v %v, %d requests", res, err, w.eng.Calls["join:C"])
	}
	// again joins nothing twice that is joined.
	if _, err := w.svc.Join(w.as(joiner), joiner, "U1", "@a_channel", false); err != nil {
		t.Fatal(err)
	}
	if res, err := w.svc.Join(w.as(joiner), joiner, "U1", "@a_channel", true); err != nil || res.State != "already_member" || w.eng.Calls["join:A"] != 1 {
		t.Errorf("a member asks again: %+v %v", res, err)
	}
	// It waits for the owner like any join.
	w2, _, _ := approvalWorld(t)
	w2.svc.Research = w2.eng
	g := joiner
	g.Approve = []string{"join"}
	if res, err := w2.svc.Join(w2.as(g), g, "U1", "+invC", true); err != nil || res.State != app.PendingApproval || w2.eng.Calls["join:C"] != 0 {
		t.Errorf("held: %+v %v", res, err)
	}
	if _, err := w2.svc.Join(w2.as(g), g, "U1", "nothing", true); !errors.As(err, new(*app.InputError)) {
		t.Errorf("no source: %v", err)
	}
}

// A job reports a source whose join nobody answered, and goes on.
func TestAJobDoesNotRepeatAnUncertainJoin(t *testing.T) {
	w := newWorld(t)
	w.eng.LoseNextJoin()
	req := w.base()
	req.Sources = []string{"+invC", "+invB"}
	job := w.start(owner, req)
	w.drain()
	got := w.status(owner, job.ID)
	if w.eng.Calls["join:C"] != 1 || got.State != "done" || got.Sources[0].Reason != "join_uncertain" {
		t.Errorf("%d requests, %s, %+v", w.eng.Calls["join:C"], got.State, got.Sources)
	}
}

func TestTheCardOfAJoinWithoutAnAnswerIsUncertain(t *testing.T) {
	w, f, _ := approvalWorld(t)
	w.svc.Research = w.eng
	w.eng.LoseNextJoin()
	g := joiner
	g.Approve = []string{"join"}
	res, err := w.svc.Join(w.as(g), g, "U1", "+invC", false)
	if err != nil {
		t.Fatal(err)
	}
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if r, _ := w.svc.Approvals.Get(ctx, res.ApprovalID); r.State != approval.Uncertain || strings.Contains(f.editText, "and done") {
		t.Errorf("%s, the card %q", r.State, f.editText)
	}
}

// A ban whose answer was lost may stand. Its end is tried all the same, and
// what is told speaks of it.
func TestAKickWhoseBanHadNoAnswerIsFinished(t *testing.T) {
	for name, c := range map[string]struct {
		unban engine.AdminResult
		err   error
		state string
		note  string
	}{
		"the ban stood, and was ended":  {engine.AdminResult{Done: "unban"}, nil, "done", "ban"},
		"they are still in":             {engine.AdminResult{Done: engine.StillMember}, nil, "", "still in the chat"},
		"its end has no answer, either": {engine.AdminResult{}, errReset, "uncertain", "may be banned"},
	} {
		w := sendWorld(t)
		m := &managed{Engine: w.eng}
		m.do = func(_ int, op engine.AdminOp) (engine.AdminResult, error) {
			if op.Op == "kick" {
				return engine.AdminResult{}, errReset
			}
			if !op.OwnBan {
				t.Error("it would end anyone's ban")
			}
			return c.unban, c.err
		}
		w.svc.Chats = m
		w.svc.Pause = func(context.Context, time.Duration) error { return nil }
		res, err := w.svc.Admin(w.as(admin), admin, "U1", kick)
		told := res.Note
		if err != nil {
			told = err.Error()
		}
		if res.State != c.state || !strings.Contains(told, c.note) || len(m.ops) < 2 {
			t.Errorf("%s: %+v %v, asked %v", name, res, err, m.ops)
		}
	}
}

// Two that ask again at once send one more request, not two.
func TestAskingToJoinAgainTwiceSendsOneMore(t *testing.T) {
	w := newWorld(t)
	w.svc.Research = w.eng
	w.eng.LoseNextJoin()
	if res, err := w.svc.Join(w.as(joiner), joiner, "U1", "+invC", false); err != nil || res.State != "uncertain" {
		t.Fatal(res, err)
	}
	// Both have looked before either asks.
	var looked, all sync.WaitGroup
	looked.Add(2)
	w.svc.Research = lookedFirst{w.eng, &looked}
	caller := w.as(joiner)
	for range 2 {
		all.Go(func() {
			if res, err := w.svc.Join(caller, joiner, "U1", "+invC", true); err != nil || res.State != "requested" {
				t.Errorf("%+v %v", res, err)
			}
		})
	}
	all.Wait()
	if n := w.eng.Calls["join_request:C"]; n != 1 {
		t.Errorf("%d requests beside the lost one", n)
	}
}

type lookedFirst struct {
	*fake.Engine
	looked *sync.WaitGroup
}

func (l lookedFirst) Membership(ctx context.Context, a engine.Account, peer string) (engine.Membership, error) {
	m, err := l.Engine.Membership(ctx, a, peer)
	l.looked.Done()
	l.looked.Wait()
	return m, err
}

// A refusal of Telegram's is the end of it for a job.
func TestAJobReportsASourceItMayNotJoin(t *testing.T) {
	for _, kind := range []error{engine.ErrNotFound, engine.ErrRejected, engine.ErrDenied} {
		w := newWorld(t)
		w.eng.FailOnce("join", &engine.Refusal{Kind: kind, Reason: "INVITE_HASH_INVALID"})
		req := w.base()
		req.Sources = []string{"+invC", "+invB"}
		job := w.start(owner, req)
		w.drain()
		if got := w.status(owner, job.ID); got.State != "done" || got.Sources[0].Reason != "denied" || got.Sources[1].State != "complete" {
			t.Errorf("%v: %s, %+v", kind, got.State, got.Sources)
		}
	}
}

// One status message stands, also when an edit has no answer.
func TestAStatusIsSentAnewOnlyWhenItsMessageIsGone(t *testing.T) {
	for name, c := range map[string]struct {
		err   error
		sends int
		code  string
	}{
		"no answer":     {errReset, 1, "internal"},
		"a flood wait":  {engine.FloodWait{Wait: time.Second}, 1, "flood_wait"},
		"it is gone":    {&engine.Refusal{Kind: engine.ErrNotFound, Reason: "MESSAGE_ID_INVALID"}, 2, "ok"},
		"it is too old": {&engine.Refusal{Kind: engine.ErrRejected, Reason: "MESSAGE_EDIT_TIME_EXPIRED"}, 2, "ok"},
		"the same text": {&engine.Refusal{Kind: engine.ErrRejected, Reason: "MESSAGE_NOT_MODIFIED"}, 1, "ok"},
	} {
		w, f := ownerWorld(t)
		in := app.StatusRequest{Key: "job", Text: "working"}
		if _, err := w.svc.OwnerStatus(w.as(agentWithOwner), agentWithOwner, in); err != nil {
			t.Fatal(err)
		}
		f.editErr = c.err
		if _, err := w.svc.OwnerStatus(w.as(agentWithOwner), agentWithOwner, in); app.Code(err) != c.code || f.sends != c.sends {
			t.Errorf("%s: %v, %d messages", name, err, f.sends)
		}
	}
}

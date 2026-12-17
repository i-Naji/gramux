package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/audit"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/outbox"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/testkit"
)

// approvalsAudited are the outcomes the audit log has for approvals given,
// newest first.
func approvalsAudited(t *testing.T, w *world) []string {
	t.Helper()
	list, err := w.svc.Audit.List(ctx, audit.Query{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		if e.Action == "approval approved" {
			out = append(out, e.Outcome)
		}
	}
	return out
}

// What was asked for is carried out only for the credential that asked, as
// long as it is allowed the same: not for a name that was given again.
func TestARevokedAccessCannotBeApproved(t *testing.T) {
	const token = "first"
	ends := map[string]func(w *world, g policy.Grant){
		"revoked": func(w *world, _ policy.Grant) { w.auth.revoke("t:" + token) },
		"made again with the same name and permissions": func(w *world, g policy.Grant) {
			w.auth.revoke("t:" + token)
			w.login("second", g)
		},
		"allowed more": func(w *world, g policy.Grant) {
			g.SendTo = append([]string{"user:501"}, g.SendTo...)
			w.login(token, g)
		},
		"expired": func(w *world, g policy.Grant) {
			g.Expires = time.Now().Add(-time.Second)
			w.login(token, g)
		},
		"asked before the access was recorded": func(w *world, _ policy.Grant) {
			w.db.Exec(`UPDATE approval SET credential = '', grant_digest = ''`)
		},
	}
	// ways are the places an owner can say yes.
	ways := map[string]struct {
		prepare func(w *world)
		approve func(t *testing.T, w *world, f *fakeBotWriter, g policy.Grant, id string)
	}{
		"on the card": {func(*world) {}, func(t *testing.T, w *world, f *fakeBotWriter, _ policy.Grant, _ string) {
			w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
		}},
		"in Saved Messages": {func(w *world) { w.svc.ApprovalsInSaved = true }, func(_ *testing.T, w *world, _ *fakeBotWriter, _ policy.Grant, _ string) {
			card := w.eng.LastSentID("user:500")
			w.eng.ChatMessages = map[string][]engine.ChatMessage{"user:500": {{ID: card + 1, Text: "ok", ReplyTo: card, Out: true}}}
			w.svc.SweepApprovals(ctx)
		}},
		"in the client": {func(w *world) { w.svc.ApprovalsByClient = anyone }, func(_ *testing.T, w *world, _ *fakeBotWriter, g policy.Grant, id string) {
			// The call that asked is still waiting for the answer.
			caller := policy.WithPrincipal(ctx, policy.Principal{Tenant: g.Tenant, Access: g.Name, Credential: "t:" + token, Grant: g})
			_, _ = w.svc.DecideAsClient(caller, g, id, true)
		}},
	}
	for where, way := range ways {
		for what, end := range ends {
			if where == "in the client" && what == "asked before the access was recorded" {
				continue // it is nobody's, so no client can answer it
			}
			t.Run(where+", "+what, func(t *testing.T) {
				w, f, g := approvalWorld(t)
				w.eng.ExtraChats = append(w.eng.ExtraChats, engine.Chat{ID: "user:500", Kind: "user", Title: "Saved Messages"})
				way.prepare(w)
				res, err := w.svc.ChatSend(w.login(token, g), g, "U1", "user:502", app.ChatSendRequest{Text: "the deal is off", IdempotencyKey: "a1"})
				if err != nil || res.State != app.PendingApproval {
					t.Fatalf("parked: %+v %v", res, err)
				}
				end(w, g)
				way.approve(t, w, f, g, res.ApprovalID)

				if n := w.eng.SentTo("user:502"); n != 0 {
					t.Errorf("%d messages were sent", n)
				}
				r, err := w.svc.Approvals.Get(ctx, res.ApprovalID)
				if err != nil {
					t.Fatal(err)
				}
				if r.State != approval.Failed || r.Reason != "access_ended" || r.Payload != "" {
					t.Errorf("the request: %+v", r)
				}
				if got := approvalsAudited(t, w); len(got) != 1 || got[0] != "forbidden" {
					t.Errorf("the audit log has the approval as %q", got)
				}
				card := f.editText
				if where == "in Saved Messages" {
					card = w.eng.TextOf(r.CardMessage)
				}
				if !strings.Contains(card, "Nothing was done") || !strings.Contains(card, "access") || strings.Contains(card, token) {
					t.Errorf("the card: %q", card)
				}
			})
		}
	}
}

// A request may work with less than its access allows. What is compared is
// the whole access, and what is carried out is the smaller part.
func TestANarrowedRequestStandsWithItsWholeAccess(t *testing.T) {
	for _, changed := range []bool{false, true} {
		w, f, g := approvalWorld(t)
		whole := g
		whole.SendTo = []string{"user:502", "user:501"}
		res, err := w.svc.ChatSend(w.login("first", whole), g, "U1", "user:502", app.ChatSendRequest{Text: "hello", IdempotencyKey: "a1"})
		if err != nil || res.State != app.PendingApproval {
			t.Fatalf("parked: %+v %v", res, err)
		}
		if changed {
			w.login("first", g) // the access itself is now what the request was
		}
		w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
		want := 1
		if changed {
			want = 0
		}
		if n := w.eng.SentTo("user:502"); n != want {
			t.Errorf("access changed %v: %d sent, want %d: %s", changed, n, want, f.editText)
		}
	}
}

// Between the press and the request to Telegram lies time: the account may
// have to connect first. An access that ends in it does nothing.
func TestAnAccessThatEndsWhileItsApprovalIsCarriedOutDoesNothing(t *testing.T) {
	chat := "user:502"
	all := admin
	all.Scopes = append([]string{policy.ScopeSend, policy.ScopeDelete}, all.Scopes...)
	all.SendTo = append([]string{chat}, all.SendTo...)
	all.Approve = []string{"send", "edit", "delete", "react", "admin"}
	for name, ask := range map[string]func(w *world, ctx context.Context) (string, error){
		"send": func(w *world, ctx context.Context) (string, error) {
			r, err := w.svc.ChatSend(ctx, all, "U1", chat, app.ChatSendRequest{Text: "x", IdempotencyKey: "k"})
			return r.ApprovalID, err
		},
		"edit": func(w *world, ctx context.Context) (string, error) {
			r, err := w.svc.ChatEdit(ctx, all, "U1", chat, 12, app.EditRequest{Text: "x"})
			return r.ApprovalID, err
		},
		"delete": func(w *world, ctx context.Context) (string, error) {
			r, err := w.svc.ChatDelete(ctx, all, "U1", chat, app.DeleteRequest{IDs: []int{12}})
			return r.ApprovalID, err
		},
		"react": func(w *world, ctx context.Context) (string, error) {
			r, err := w.svc.ChatReact(ctx, all, "U1", chat, 12, app.ReactRequest{Emoji: "👍"})
			return r.ApprovalID, err
		},
		"admin": func(w *world, ctx context.Context) (string, error) {
			r, err := w.svc.Admin(ctx, all, "U1", engine.AdminOp{Op: "profile_set", About: "x"})
			return r.ApprovalID, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, f, _ := approvalWorld(t)
			touched := &touches{Engine: w.eng}
			w.svc.Chats = touched
			id, err := ask(w, w.login("first", all))
			if err != nil || id == "" {
				t.Fatalf("parked: %q %v", id, err)
			}
			// The last look before acting finds the access gone.
			w.auth.after = func(asked int) {
				if asked == 2 {
					w.auth.revoke("t:first")
				}
			}
			w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
			if touched.n != 0 {
				t.Errorf("Telegram was asked for it %d times", touched.n)
			}
			r, _ := w.svc.Approvals.Get(ctx, id)
			if r.State != approval.Failed || r.Reason != "access_ended" || !strings.Contains(f.editText, "Nothing was done") {
				t.Errorf("the request: %+v\nthe card: %q", r, f.editText)
			}
			if got := approvalsAudited(t, w); len(got) != 1 || got[0] != "forbidden" {
				t.Errorf("the audit log has the approval as %q", got)
			}
		})
	}
}

// touches counts the requests that would change something.
type touches struct {
	*fake.Engine
	n int
}

func (e *touches) SendTo(ctx context.Context, a engine.Account, chat string, id int64, text string, o engine.SendOptions) (int, error) {
	e.n++
	return e.Engine.SendTo(ctx, a, chat, id, text, o)
}

func (e *touches) EditMessage(ctx context.Context, a engine.Account, chat string, id int, text string) error {
	e.n++
	return e.Engine.EditMessage(ctx, a, chat, id, text)
}

func (e *touches) DeleteMessages(ctx context.Context, a engine.Account, chat string, ids []int) error {
	e.n++
	return e.Engine.DeleteMessages(ctx, a, chat, ids)
}

func (e *touches) React(ctx context.Context, a engine.Account, chat string, id int, emoji string) error {
	e.n++
	return e.Engine.React(ctx, a, chat, id, emoji)
}

func (e *touches) Admin(ctx context.Context, a engine.Account, op engine.AdminOp) (engine.AdminResult, error) {
	e.n++
	return e.Engine.Admin(ctx, a, op)
}

// Two accesses that share a name, one after the other, share no approval.
func TestAnApprovalBelongsToTheCredentialThatAsked(t *testing.T) {
	w, f, g := approvalWorld(t)
	w.svc.ApprovalsByClient = anyone
	req := app.ChatSendRequest{Text: "the deal is off", IdempotencyKey: "a1"}
	first, err := w.svc.ChatSend(w.login("first", g), g, "U1", "user:502", req)
	if err != nil {
		t.Fatal(err)
	}
	second := w.login("second", g)
	if _, err := w.svc.ApprovalStatus(second, g, first.ApprovalID, 0); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("another credential reads it: %v", err)
	}
	if _, err := w.svc.ApprovalPrompt(second, g, first.ApprovalID); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("another credential is shown it: %v", err)
	}
	if _, err := w.svc.DecideAsClient(second, g, first.ApprovalID, true); !errors.Is(err, policy.ErrForbidden) || w.eng.SentTo("user:502") != 0 {
		t.Errorf("another credential approves it: %v", err)
	}
	own, err := w.svc.ChatSend(second, g, "U1", "user:502", req)
	if err != nil || own.ApprovalID == first.ApprovalID || f.sends != 2 {
		t.Errorf("the same write of another credential waits for the first one's card: %+v %v", own, err)
	}
	if _, err := w.svc.ChatSend(ctx, g, "U1", "user:502", req); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a write of nobody was held: %v", err)
	}
	// One from before credentials were kept belongs to nobody, whoever has the
	// name now.
	w.db.Exec(`UPDATE approval SET credential = '', grant_digest = '', state = 'approved', result = '{}' WHERE id = ?`, first.ApprovalID)
	if _, err := w.svc.ApprovalStatus(second, g, first.ApprovalID, 0); !errors.Is(err, app.ErrNotFound) {
		t.Errorf("an old outcome: %v", err)
	}
}

// Each tenant has its own bots and its own owner.
func TestEachTenantsOwnerDecidesItsOwnWrites(t *testing.T) {
	w, f, g := approvalWorld(t)
	otherBot := engine.Account{Tenant: "T2", User: "cards"}
	w.svc.ApprovalBots["T2"] = otherBot
	w.isUser(otherBot, 901)
	if _, err := w.db.Exec(`INSERT INTO bot_owner (tenant, account, owner_id, paired_at) VALUES ('T2', 'cards', 43, 1)`); err != nil {
		t.Fatal(err)
	}
	g2 := g
	g2.Tenant, g2.Accounts = "T2", []string{"U2"}
	res, err := w.svc.ChatSend(w.as(g2), g2, "U2", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "k"})
	if err != nil || f.lastBot != otherBot || f.lastChat != "user:43" {
		t.Fatalf("the card went to %v, %s: %+v %v", f.lastBot, f.lastChat, res, err)
	}
	// The owner of T1 presses with what only the card of T2 carries.
	p := cardPress(t, f, true)
	p.Chat, p.FromID = "user:42", "user:42"
	w.svc.HandlePress(ctx, cardBot, p)
	if r, _ := w.svc.Approvals.Get(ctx, res.ApprovalID); r.State != approval.Pending {
		t.Errorf("another tenant's owner decided it: %+v", r)
	}
	w.svc.HandlePress(ctx, otherBot, botstore.Press{Chat: "user:43", FromID: "user:43", Data: p.Data})
	if r, _ := w.svc.Approvals.Get(ctx, res.ApprovalID); r.State == approval.Pending {
		t.Errorf("its own owner did not decide it: %+v", r)
	}
	delete(w.svc.ApprovalBots, "T2")
	if _, err := w.svc.ChatSend(w.as(g2), g2, "U2", "user:502", app.ChatSendRequest{Text: "y", IdempotencyKey: "k2"}); !errors.Is(err, app.ErrUnsupported) {
		t.Errorf("a tenant without a bot used another's: %v", err)
	}
}

// A job reads, joins and delivers for the access that started it, and stops
// when that access does.
func TestARevokedClientsJobStops(t *testing.T) {
	revoke := func(w *world) { w.auth.revoke("t:first") }
	for name, c := range map[string]struct {
		// after is the engine call after which the access ends, at the next
		// look at it but skip; "" is before the job runs at all.
		after string
		skip  int
		end   func(w *world)
		// not are calls that must not have been made.
		not       []string
		hasResult bool
		reason    string
	}{
		"before it begins": {"", 0, revoke, []string{"resolve:@a_channel"}, false, "revoked"},
		"made again with the same name": {"", 0, func(w *world) { revoke(w); w.login("second", owner) },
			[]string{"resolve:@a_channel"}, false, "revoked"},
		"changed": {"", 0, func(w *world) {
			g := owner
			g.Sources = []string{"@a_channel"}
			w.login("first", g)
		}, []string{"resolve:@a_channel"}, false, "changed"},
		"expired": {"", 0, func(w *world) {
			g := owner
			g.Expires = time.Now().Add(-time.Second)
			w.login("first", g)
		}, []string{"resolve:@a_channel"}, false, "expired"},
		"from before the access was recorded": {"", 0, func(w *world) { w.db.Exec(`UPDATE job SET credential = '', grant_digest = ''`) },
			[]string{"resolve:@a_channel"}, false, "no longer identifies"},
		"before a join":     {"membership:A", 0, revoke, []string{"join:A"}, false, "revoked"},
		"while it reads":    {"history:A", 0, revoke, []string{"link:A"}, false, "revoked"},
		"before a delivery": {"link:A", 1, revoke, []string{"send:self"}, true, "revoked"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			job, _, err := w.svc.Start(w.login("first", owner), owner, w.base())
			if err != nil {
				t.Fatal(err)
			}
			if c.after == "" {
				c.end(w)
			} else {
				skip := c.skip
				w.auth.after = func(int) {
					if w.eng.CallCounts()[c.after] == 0 {
						return
					}
					if skip == 0 {
						c.end(w)
					}
					skip--
				}
			}
			w.drain()
			got := w.status(owner, job.ID)
			if got.State != jobs.Failed || !strings.Contains(got.Reason, c.reason) || strings.Contains(got.Reason, "first") {
				t.Errorf("the job: %s, %q", got.State, got.Reason)
			}
			calls := w.eng.CallCounts()
			for _, not := range c.not {
				if calls[not] != 0 {
					t.Errorf("%s was still called: %v", not, calls)
				}
			}
			if len(w.eng.Delivered()) != 0 {
				t.Error("a result was delivered")
			}
			if c.hasResult {
				if got.Delivery.State != app.DeliveryFailed || got.Delivery.Reason != "access_ended" {
					t.Errorf("delivery: %+v", got.Delivery)
				}
				w.result(owner, job.ID) // what was found stays readable
			}
			before := len(calls)
			w.clk.Add(time.Hour)
			w.drain()
			if after := w.eng.CallCounts(); len(after) != before {
				t.Errorf("it went on later: %v", after)
			}
		})
	}
}

// A delivery whose answer was lost may have arrived: stopping does not say
// that it failed.
func TestAStoppedDeliveryInDoubtStaysUncertain(t *testing.T) {
	w := newWorld(t)
	job, _, err := w.svc.Start(w.login("first", owner), owner, w.base())
	if err != nil {
		t.Fatal(err)
	}
	w.eng.Break(true, false) // sent, with the answer lost
	w.drain()
	w.auth.revoke("t:first")
	w.clk.Add(time.Minute)
	w.drain()
	if got := w.status(owner, job.ID); got.State != jobs.Failed || got.Delivery.State != outbox.Uncertain {
		t.Errorf("the job: %+v", got)
	}
}

// A step that is cut off asks again later: that is no revocation.
func TestAStepThatIsCutOffDoesNotEndTheJob(t *testing.T) {
	w := newWorld(t)
	job, _, err := w.svc.Start(w.as(owner), owner, w.base())
	if err != nil {
		t.Fatal(err)
	}
	cut, cancel := context.WithCancel(ctx)
	w.worker.Authority = cutOff{w.auth, cancel}
	if _, err := w.runner.RunOne(cut); err != nil {
		t.Fatal(err)
	}
	if got := w.status(owner, job.ID); got.State != jobs.Waiting {
		t.Fatalf("after a stop: %+v", got)
	}
	w.worker.Authority = w.auth
	w.clk.Add(time.Second)
	w.drain()
	if got := w.status(owner, job.ID); got.State != jobs.Done {
		t.Errorf("after a restart: %s %s", got.State, got.Reason)
	}
}

// cutOff is an authority that cannot answer, because the request ends.
type cutOff struct {
	*accesses
	cancel func()
}

func (c cutOff) Current(context.Context, string, string) (policy.Grant, error) {
	c.cancel()
	return policy.Grant{}, context.Canceled
}

// decider records what the owner answered about a remote client.
type decider struct{ answers []string }

func (d *decider) Decide(_ context.Context, tenant, choice string) (string, string, error) {
	d.answers = append(d.answers, tenant+" "+choice)
	return "approved", "claude", nil
}

// A remote client gets an access of one tenant. Its owner is asked, and no
// other owner can answer.
func TestTheOwnerOfTheOfferedAccessesIsAskedAboutAClient(t *testing.T) {
	w, f, _ := approvalWorld(t)
	otherBot, d := engine.Account{Tenant: "T2", User: "cards"}, &decider{}
	if _, err := w.db.Exec(`INSERT INTO bot_owner (tenant, account, owner_id, paired_at) VALUES ('T2', 'cards', 43, 1)`); err != nil {
		t.Fatal(err)
	}
	w.svc.ApprovalBots["T2"] = otherBot
	w.svc.OwnerBots = map[string]engine.Account{"T1": cardBot, "T2": otherBot}
	w.svc.OAuth, w.svc.OAuthTenant = d, func() string { return "T2" }
	if err := w.svc.AskOAuth(ctx, "T2", "Claude", "https://x.test/cb", "K7QX", []app.Choice{{ID: "c1", Access: "claude"}, {ID: "c2"}}); err != nil || f.lastBot != otherBot || f.lastChat != "user:43" {
		t.Fatalf("asked %v in %s: %v", f.lastBot, f.lastChat, err)
	}
	data := f.buttons[0][0].Data
	w.svc.HandlePress(ctx, cardBot, botstore.Press{Chat: "user:42", FromID: "user:42", Data: data})
	if len(d.answers) != 0 {
		t.Errorf("the owner of T1 answered: %v", d.answers)
	}
	w.svc.HandlePress(ctx, otherBot, botstore.Press{Chat: "user:43", FromID: "user:43", Data: data})
	if len(d.answers) != 1 || d.answers[0] != "T2 c1" {
		t.Errorf("the owner of T2 answered: %v", d.answers)
	}
}

func TestAnAlertGoesToTheOwnerOfItsTenant(t *testing.T) {
	w, f := ownerWorld(t)
	otherBot := engine.Account{Tenant: "T2", User: "mybot"}
	if _, err := w.db.Exec(`INSERT INTO bot_owner (tenant, account, owner_id, paired_at) VALUES ('T2', 'mybot', 43, 1)`); err != nil {
		t.Fatal(err)
	}
	w.svc.OwnerBots["T2"] = otherBot
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		w.svc.RunAlerts(ctx, []app.AlertRule{{Name: "all", Account: u2, Chats: []string{"*"}}}, slog.New(slog.DiscardHandler))
		close(done)
	}()
	time.Sleep(100 * time.Millisecond) // the loop takes its cursor
	w.eng.Log.Add(engine.Change{Kind: engine.ChangeNew, Chat: "chat:601", Message: &engine.ChatMessage{ID: 3, Text: "lunch?"}})
	testkit.Eventually(t, "the alert was sent", func() bool { n, _ := f.sent(); return n == 1 })
	cancel()
	<-done
	if f.lastBot != otherBot || f.lastChat != "user:43" {
		t.Errorf("the alert went to %v, %s", f.lastBot, f.lastChat)
	}
}

// A credential comes from a secret. Nothing that people or agents see has it.
func TestACredentialIsNeverShown(t *testing.T) {
	const token = "a-hash-of-a-secret"
	w, f, g := approvalWorld(t)
	log := logged(w)
	caller := w.login(token, g)
	res, err := w.svc.ChatSend(caller, g, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	shown := []any{res}
	card := f.lastText
	w.auth.revoke("t:" + token)
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	st, err := w.svc.ApprovalStatus(caller, g, res.ApprovalID, 0)
	if err != nil || st.State != approval.Failed {
		t.Fatalf("status: %+v %v", st, err)
	}
	entries, _ := w.svc.AuditOwn(caller, g, app.AuditQuery{})
	denied, _ := w.svc.AuditOwn(caller, g, app.AuditQuery{DeniedOnly: true})
	if len(denied.Entries) != 1 {
		t.Errorf("refusals in the audit log: %+v", denied.Entries)
	}
	job, _, err := w.svc.Start(w.login(token+"2", owner), owner, w.base())
	if err != nil {
		t.Fatal(err)
	}
	w.auth.revoke("t:" + token + "2")
	w.drain()
	shown = append(shown, st, entries, job, w.status(owner, job.ID), app.Explain(policy.ErrAccessEnded))
	raw, err := json.Marshal(shown)
	if err != nil {
		t.Fatal(err)
	}
	for where, text := range map[string]string{"an answer": string(raw), "the card": card + f.editText, "the log": log.String()} {
		if strings.Contains(text, token) {
			t.Errorf("%s has it: %s", where, text)
		}
	}
}

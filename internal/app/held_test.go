package app_test

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/policy"
)

// What a write does can change between the question and the answer. Then
// nothing is done, and nobody is asked a second time.
func TestWhatChangedSinceItWasApprovedIsNotDone(t *testing.T) {
	for name, c := range map[string]struct {
		sort   string
		ask    write
		change func(t *testing.T, w *world)
	}{
		"an inline result": {"send", replies["inline send"], func(_ *testing.T, w *world) { w.eng.Offer = "send me money" }},
		"a scheduled message": {"send", inBotChat["scheduled send now"], func(_ *testing.T, w *world) {
			w.svc.Chats = &scheduled{Engine: w.eng, ms: []engine.ChatMessage{{ID: 3, Text: "you are fired", Out: true}}}
		}},
		"the files that waited": {"send", replies["file"], func(t *testing.T, w *world) {
			files, _ := filepath.Glob(filepath.Join(w.svc.FilesDir, ".staging", "*", "0"))
			if len(files) != 1 {
				t.Fatalf("waiting: %q", files)
			}
			if err := os.WriteFile(files[0], []byte("no"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		"a request of an older build": {"send", replies["send"], func(_ *testing.T, w *world) {
			w.db.Exec(`UPDATE approval SET payload = '{"text":"ok"}'`)
		}},
		"an operation of another build": {"send", replies["send"], func(_ *testing.T, w *world) {
			w.db.Exec(`UPDATE approval SET action = 'send'`)
		}},
		"the text in the database": {"send", replies["send"], func(_ *testing.T, w *world) {
			w.db.Exec(`UPDATE approval SET payload = replace(payload, '"ok"', '"pay"')`)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w, f, spy, msg := gateWorld(t)
			g := writing("U1", "user:501", "user:502")
			g.Approve = []string{c.sort}
			if err := c.ask(w, w.as(g), g, target{"U1", "user:502", msg}); err != nil {
				t.Fatal(err)
			}
			id, cards := w.pending()[0].ID, f.sends
			c.change(t, w)
			w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
			r := w.state(id)
			if r.State != approval.Failed || r.Reason != "changed" || !strings.Contains(f.editText, "Nothing was done") {
				t.Errorf("the request: %s %q, the card %q", r.State, r.Reason, f.editText)
			}
			if spy.n != 0 || f.sends != cards || len(w.pending()) != 0 {
				t.Errorf("%d requests to Telegram, %d more cards, %d wait", spy.n, f.sends-cards, len(w.pending()))
			}
		})
	}
}

func TestAButtonThatMeansSomethingElseIsNotPressed(t *testing.T) {
	w, f, spy, _ := gateWorld(t)
	swapped := &otherButton{guarded: spy, carries: "help"}
	w.svc.Chats = swapped
	g := writing("U1", "user:502")
	g.Approve = []string{"press"}
	res, err := w.svc.BotPress(w.as(g), g, "U1", shopBot, app.BotPress{MessageID: 5, Expect: "Pay 1 €", WaitSeconds: -1})
	if err != nil || res.State != app.PendingApproval || !strings.Contains(f.lastText, "Pay 1 €") || strings.Contains(f.lastText, "help") {
		t.Fatalf("asked: %+v %v, the card %q", res, err, f.lastText)
	}
	swapped.carries = "pay:1000"
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if r := w.state(res.ApprovalID); r.Reason != "changed" || swapped.pressed != 0 {
		t.Errorf("%+v, %d presses", r, swapped.pressed)
	}
}

type otherButton struct {
	*guarded
	carries string
	pressed int
}

func (b *otherButton) FindButton(_ context.Context, _ engine.Account, _ string, _, _, _ int, expect string) (engine.Button, error) {
	return engine.Button{Text: expect, Digest: b.carries}, nil
}
func (b *otherButton) PressButton(context.Context, engine.Account, string, int, int, int, string, string) (engine.CallbackAnswer, error) {
	b.pressed++
	return engine.CallbackAnswer{}, nil
}

func stagedNow(t *testing.T, w *world) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(w.svc.FilesDir, ".staging"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// The copy that the owner approved is sent, whatever became of the file.
func TestAFileThatWaitsIsSentAsItWasApproved(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, w *world, f *fakeBotWriter){
		"approved": func(t *testing.T, w *world, f *fakeBotWriter) {
			w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
			if got := w.eng.LastFile; string(got.Data) != "the contract" || got.Name != "contract.txt" || got.Caption != "sign" {
				t.Errorf("sent: %+v", got)
			}
		},
		"denied": func(t *testing.T, w *world, f *fakeBotWriter) {
			w.svc.HandlePress(ctx, cardBot, cardPress(t, f, false))
		},
		"expired": func(_ *testing.T, w *world, _ *fakeBotWriter) {
			w.clk.Add(time.Hour)
			w.svc.SweepApprovals(ctx)
		},
		"over after a crash": func(_ *testing.T, w *world, _ *fakeBotWriter) {
			w.db.Exec(`UPDATE approval SET state = 'denied'`)
			w.svc.SweepApprovals(ctx)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, f, spy, _ := gateWorld(t)
			path := filepath.Join(w.svc.FilesDir, "T1", "U1", app.OwnerFolder, "contract.txt")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("the contract"), 0o644); err != nil {
				t.Fatal(err)
			}
			g := writing("U1", "user:502")
			g.Scopes, g.Approve = append(g.Scopes, policy.ScopeFiles), []string{"send"}
			in := app.FileSendRequest{Path: "owner/contract.txt", Caption: "sign"}
			res, err := w.svc.ChatSendFile(w.as(g), g, "U1", "user:502", in)
			if err != nil || res.State != app.PendingApproval || spy.n != 0 {
				t.Fatalf("asked: %+v %v, %d requests", res, err, spy.n)
			}
			if !strings.Contains(f.lastText, "contract.txt") || !strings.Contains(f.lastText, "12 bytes") || !strings.Contains(f.lastText, "sign") {
				t.Errorf("the card: %q", f.lastText)
			}
			if again, err := w.svc.ChatSendFile(w.as(g), g, "U1", "user:502", in); err != nil || again.ApprovalID != res.ApprovalID {
				t.Errorf("asked again: %+v %v", again, err)
			}
			dir := filepath.Join(w.svc.FilesDir, ".staging")
			if got := stagedNow(t, w); !slices.Equal(got, []string{res.ApprovalID}) {
				t.Fatalf("waiting: %q", got)
			}
			for p, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, res.ApprovalID): 0o700, filepath.Join(dir, res.ApprovalID, "0"): 0o600} {
				if info, err := os.Stat(p); err != nil || info.Mode().Perm() != want {
					t.Errorf("%s: %v %v", p, info.Mode(), err)
				}
			}
			// No file tool gets there.
			for _, p := range []string{"../../.staging/" + res.ApprovalID + "/0", filepath.Join(dir, res.ApprovalID, "0"), ".staging/" + res.ApprovalID + "/0"} {
				if _, err := w.svc.ChatSendFile(w.as(g), g, "U1", "user:502", app.FileSendRequest{Path: p}); app.Code(err) != "invalid_request" {
					t.Errorf("%s: %v", p, err)
				}
			}
			if err := os.WriteFile(path, []byte("another text"), 0o600); err != nil {
				t.Fatal(err)
			}
			// Another file under the same name is another request.
			if other, err := w.svc.ChatSendFile(w.as(g), g, "U1", "user:502", in); err != nil || other.ApprovalID == res.ApprovalID {
				t.Errorf("another content: %+v %v", other, err)
			} else {
				w.db.Exec(`DELETE FROM approval WHERE id = ?`, other.ApprovalID)
				f.buttons = [][]engine.OutButton{{{Data: "apv:y:" + res.ApprovalID + ":" + w.state(res.ApprovalID).Nonce}, {Data: "apv:n:" + res.ApprovalID + ":" + w.state(res.ApprovalID).Nonce}}}
			}
			end(t, w, f)
			w.svc.SweepApprovals(ctx)
			if left := stagedNow(t, w); len(left) != 0 {
				t.Errorf("left behind: %q", left)
			}
		})
	}
}

func TestTheSweepOfWaitingFilesKeepsToItsOwn(t *testing.T) {
	w, _, _, _ := gateWorld(t)
	g := writing("U1", "user:502")
	g.Approve = []string{"send"}
	res, err := w.svc.ChatSendFile(w.as(g), g, "U1", "user:502", app.FileSendRequest{Data: base64.StdEncoding.EncodeToString([]byte("x")), Name: "a.txt"})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(w.svc.FilesDir, ".staging")
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"mine", "new-0000000000000001", "new-0000000000000002", "00000000aa"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(dir, "00000000bb")); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "new-0000000000000001"), old, old); err != nil {
		t.Fatal(err)
	}
	w.svc.SweepApprovals(ctx)
	want := []string{res.ApprovalID, "mine", "new-0000000000000002"}
	slices.Sort(want)
	if got := stagedNow(t, w); !slices.Equal(got, want) {
		t.Errorf("left %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil {
		t.Errorf("what a link led to: %v", err)
	}
}

// Every write looks whether its access still stands right before it acts, also
// those that never wait.
func TestNoWriteIsMadeForAnAccessThatEnded(t *testing.T) {
	for _, table := range []map[string]write{replies, changes, wholeChat, inBotChat, bySort["send"], bySort["press"], bySort["join"], bySort["admin"]} {
		for name, run := range table {
			w, _, spy, msg := gateWorld(t)
			g := writing("U1", "user:501", "user:502", "chat:601")
			g.Scopes = append(g.Scopes, policy.ScopeJoin)
			caller := w.login("tok", g)
			w.auth.revoke("t:tok")
			if err := run(w, caller, g, target{"U1", "user:502", msg}); app.Code(err) != "forbidden" || spy.n != 0 || w.eng.CallCounts()["join:A"] != 0 {
				t.Errorf("%s: %v, %d requests", name, err, spy.n)
			}
		}
	}
}

// A write that nobody entered in the table does nothing.
func TestAnOperationThatIsNotInTheTableDoesNothing(t *testing.T) {
	app.WithoutOperation("chat send", func() {
		w := sendWorld(t)
		if _, err := w.svc.ChatSend(w.as(sender), sender, "U1", "user:502", app.ChatSendRequest{Text: "x"}); app.Code(err) != "internal" || w.eng.SentTo("user:502") != 0 {
			t.Errorf("send: %v", err)
		}
	})
	for _, effect := range app.EffectsForTest() {
		if !slices.Contains(app.WritesForTest(), effect) {
			t.Errorf("%s is not in the table", effect)
		}
		app.WithoutOperation(effect, func() {
			w := newWorld(t)
			w.start(owner, w.base())
			for range 40 {
				_, _ = w.runner.RunOne(ctx)
				w.clk.Add(time.Minute)
			}
			calls := w.eng.CallCounts()
			if effect == "research join" && calls["join:A"]+calls["join:C"] != 0 || effect == "research deliver" && len(w.eng.Delivered()) != 0 {
				t.Errorf("without %s in the table: %v", effect, calls)
			}
		})
	}
}

// A job cannot wait for a person, so where the owner wants to be asked about
// joining it does not join. It reads what is open and says what is not.
func TestAJobThatMayNotJoinSaysWhatItMissed(t *testing.T) {
	w := newWorld(t)
	g := owner
	g.Approve = []string{"join"}
	job := w.start(g, w.base())
	w.drain()
	if got := w.status(g, job.ID); got.State != jobs.Done {
		t.Fatalf("the job: %+v", got)
	}
	calls := w.eng.CallCounts()
	for call, n := range calls {
		if strings.HasPrefix(call, "join:") && n != 0 {
			t.Errorf("%s was called", call)
		}
	}
	r := w.result(g, job.ID)
	if c := coverage(r, "@a_channel"); c.Status != app.Complete {
		t.Errorf("a public channel: %+v", c)
	}
	if c := coverage(r, "+invC"); c.Status != app.Missing || c.Reason != "needs_join" {
		t.Errorf("a private one: %+v", c)
	}
}

// After five minutes without a look nobody knows what the owner moved.
func TestAFolderThatCannotBeReadStopsCounting(t *testing.T) {
	w := sendWorld(t)
	w.eng.FolderList = []engine.Folder{{ID: 2, Title: "Work", Include: []string{"user:502"}}}
	g := policy.Grant{Name: "x", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeSend}, SendTo: []string{"folder:Work"}}
	send := func() error {
		w.eng.FailOnce("folders", engine.ErrUnavailable)
		w.svc.ResolveLists(ctx, g, "U1")
		_, err := w.svc.ChatSend(ctx, g, "U1", "user:502", app.ChatSendRequest{Text: "x"})
		return err
	}
	w.svc.ResolveLists(ctx, g, "U1")
	w.clk.Add(4 * time.Minute)
	if err := send(); err != nil {
		t.Errorf("after four minutes: %v", err)
	}
	w.clk.Add(2 * time.Minute)
	if err := send(); app.Code(err) != "forbidden" {
		t.Errorf("after six minutes: %v", err)
	}
	w.svc.ResolveLists(ctx, g, "U1")
	if _, err := w.svc.ChatSend(ctx, g, "U1", "user:502", app.ChatSendRequest{Text: "x"}); err != nil {
		t.Errorf("once it is read again: %v", err)
	}
}

// The owner sees every field, and is told when one is shortened.
func TestACardShowsAllOfARequest(t *testing.T) {
	w, f, _, _ := gateWorld(t)
	g := writing("U1", "user:501", "chat:601")
	g.Approve = []string{"admin", "send"}
	until := time.Date(2027, 1, 2, 3, 4, 0, 0, time.UTC)
	if _, err := w.svc.Admin(w.as(g), g, "U1", engine.AdminOp{Op: "ban", Chat: "chat:601", User: "user:777", Until: until}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"admin ban", "chat:601", "user:777", "until: 2027-01-02 03:04 UTC"} {
		if !strings.Contains(f.lastText, want) {
			t.Errorf("the card lacks %q: %q", want, f.lastText)
		}
	}
	if _, err := w.svc.Admin(w.as(g), g, "U1", engine.AdminOp{Op: "promote", Chat: "chat:601", User: "user:778", Rank: "king", Title: strings.Repeat("🎈", 5000)}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.lastText, "rank: king") || !strings.Contains(f.lastText, "shortened: ") || !strings.Contains(f.lastText, "You do not see all of it") || len(f.lastText) > 4*4096 {
		t.Errorf("a long field: %q", f.lastText)
	}
	long := strings.Repeat("a", 9000) + "THE END"
	if _, err := w.svc.ChatSend(w.as(g), g, "U1", "user:501", app.ChatSendRequest{Text: long, ReplyTo: 7}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.lastText, "THE END") || !strings.Contains(f.lastText, "shortened: ") || !strings.Contains(f.lastText, "answers message 7") {
		t.Errorf("a long text: %q", f.lastText[len(f.lastText)-200:])
	}
}

var _ = fake.SelfID

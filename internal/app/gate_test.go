package app_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

const shopBot = "@shop_bot"

// bySort are the writes that each word of --approve holds.
var bySort = map[string]map[string]write{
	"send": {
		"send": replies["send"], "send later": replies["send later"], "file": replies["file"], "album": replies["album"], "card": replies["card"],
		"table": replies["table"], "inline send": replies["inline send"], "poll": inBotChat["poll"], "forward": inBotChat["forward to it"],
		"scheduled send now": inBotChat["scheduled send now"],
		"bot send": func(w *world, ctx context.Context, g policy.Grant, _ target) error {
			_, err := w.svc.BotSend(ctx, g, "U1", shopBot, app.BotSend{Text: "hi", WaitSeconds: -1})
			return err
		},
		"bot start": func(w *world, ctx context.Context, g policy.Grant, _ target) error {
			_, err := w.svc.BotSend(ctx, g, "U1", shopBot, app.BotSend{Start: true, WaitSeconds: -1})
			return err
		},
	},
	"edit":   {"edit": changes["edit"], "pin": changes["pin"], "unpin": changes["unpin"], "unpin all": wholeChat["unpin all"], "poll close": changes["poll close"]},
	"delete": {"delete": changes["delete"], "scheduled delete": wholeChat["scheduled delete"]},
	"react":  {"react": changes["react"], "poll vote": changes["poll vote"]},
	"press": {"bot press": func(w *world, ctx context.Context, g policy.Grant, _ target) error {
		ms, err := w.eng.BotMessages(ctx, u1, shopBot, 0, 10)
		if err != nil {
			return err
		}
		_, err = w.svc.BotPress(ctx, g, "U1", shopBot, app.BotPress{MessageID: ms[len(ms)-1].ID, Row: 0, Column: 1, Expect: "Help", WaitSeconds: -1})
		return err
	}},
	"join": {"leave": func(w *world, ctx context.Context, g policy.Grant, _ target) error {
		return wholeChat["leave"](w, ctx, g, target{"U1", "chat:601", 0})
	}, "join": func(w *world, ctx context.Context, g policy.Grant, _ target) error {
		w.svc.Research = w.eng
		_, err := w.svc.Join(ctx, g, "U1", "@a_channel", false)
		return err
	}},
	"admin": {"block": inBotChat["block"], "rename": inBotChat["contact rename"], "sticker": inBotChat["sticker"],
		"story": func(w *world, ctx context.Context, g policy.Grant, _ target) error {
			_, err := w.svc.Admin(ctx, g, "U1", engine.AdminOp{Op: "story_post", Data: "eA==", Name: "a.jpg"})
			return err
		},
		"group": func(w *world, ctx context.Context, g policy.Grant, _ target) error {
			_, err := w.svc.Admin(ctx, g, "U1", engine.AdminOp{Op: "group_create", Kind: "group", Title: "x"})
			return err
		}},
}

// gateWorld is a world whose writes to Bob can wait for approval, with a
// message of the account's own in his chat and a conversation with a bot.
func gateWorld(t *testing.T) (*world, *fakeBotWriter, *guarded, int) {
	t.Helper()
	w, f, _ := approvalWorld(t)
	msg, err := w.eng.SendTo(ctx, u1, "user:502", 1, "mine", engine.SendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.eng.StartBot(ctx, u1, shopBot, 2, ""); err != nil {
		t.Fatal(err)
	}
	spy := &guarded{Engine: w.eng}
	w.svc.Chats, w.svc.FilesDir = spy, t.TempDir()
	return w, f, spy, msg
}

func (w *world) waiting() []approval.Request {
	w.t.Helper()
	return w.pending()
}

// Every kind of a write that the owner wants to be asked about waits, does
// nothing meanwhile, and is done once.
func TestApproveHoldsEveryWriteOfItsSort(t *testing.T) {
	requests := map[string]int{"file": 2, "album": 3, "join": 0}
	for sort, writes := range bySort {
		for name, run := range writes {
			t.Run(sort+"/"+name, func(t *testing.T) {
				w, f, spy, msg := gateWorld(t)
				g := writing("U1", "user:501", "user:502", "chat:601")
				g.Scopes = append(g.Scopes, policy.ScopeJoin)
				g.Approve = []string{sort}
				if err := run(w, w.as(g), g, target{"U1", "user:502", msg}); err != nil {
					t.Fatalf("asked: %v", err)
				}
				if n := len(w.waiting()); spy.n != 0 || n != 1 {
					t.Fatalf("%d requests to Telegram before the approval, %d cards", spy.n, n)
				}
				press := cardPress(t, f, true)
				w.svc.HandlePress(ctx, cardBot, press)
				w.svc.HandlePress(ctx, cardBot, press)
				want, odd := requests[name]
				if !odd {
					want = 1
				}
				if spy.n != want {
					t.Errorf("after the approval %d requests, want %d: %q", spy.n, want, f.editText)
				}
				if n := len(w.waiting()); n != 0 || !strings.Contains(f.editText, "done") {
					t.Errorf("%d wait again, the card: %q", n, f.editText)
				}
				// The other words do not hold it.
				for other := range bySort {
					if other != sort {
						g.Approve = append(g.Approve, other)
					}
				}
				g.Approve = g.Approve[1:]
				w2, _, spy2, msg2 := gateWorld(t)
				if err := run(w2, w2.as(g), g, target{"U1", "user:502", msg2}); err != nil || spy2.n == 0 && name != "join" || len(w2.waiting()) != 0 {
					t.Errorf("without its word: %v, %d requests, %d wait", err, spy2.n, len(w2.waiting()))
				}
			})
		}
	}
}

// What the owner named and nobody can tell may be the chat at hand.
func TestAnUnresolvedApproveChatHoldsTheWrite(t *testing.T) {
	for name, c := range map[string]struct {
		list    []string
		prepare func(w *world)
	}{
		"a name nobody resolved": {[]string{"@bob_name"}, func(*world) {}},
		"a folder that is gone":  {[]string{"folder:Work"}, func(*world) {}},
		"among chats that are known": {[]string{"user:501", "folder:Work"}, func(w *world) {
			w.eng.FolderList = []engine.Folder{{ID: 2, Title: "Home"}}
		}},
		"a folder that cannot be read": {[]string{"user:501", "folder:Work"}, func(w *world) {
			w.eng.FailOnce("folders", engine.ErrUnavailable)
		}},
		"a folder that cannot be told whole": {[]string{"folder:Work"}, func(w *world) {
			w.eng.FolderList = []engine.Folder{{ID: 2, Title: "Work", Contacts: true}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w, _, g := approvalWorld(t)
			c.prepare(w)
			g.ApproveChats = c.list
			w.svc.ResolveFolders(ctx, g, "U1")
			res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "k"})
			if err != nil || res.State != app.PendingApproval || w.eng.SentTo("user:502") != 0 {
				t.Errorf("%+v %v, %d sent", res, err, w.eng.SentTo("user:502"))
			}
		})
	}
	// One that is known holds only what it names.
	w, _, g := approvalWorld(t)
	w.eng.FolderList = []engine.Folder{{ID: 2, Title: "Work", Include: []string{"user:501"}}}
	g.ApproveChats = []string{"folder:Work"}
	w.svc.ResolveFolders(ctx, g, "U1")
	if res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "x", IdempotencyKey: "k"}); err != nil || res.State != app.ActionDone {
		t.Errorf("a chat outside of the folder: %+v %v", res, err)
	}
}

func TestAnAccountWideWriteCannotPassByNamingAChat(t *testing.T) {
	for _, chat := range []string{"", "user:999"} {
		w, _, g := approvalWorld(t)
		g.Scopes = append([]string{policy.ScopeAdmin, policy.ScopeChats}, g.Scopes...)
		g.Approve, g.ApproveChats = []string{"admin"}, []string{"user:501"}
		res, err := w.svc.Admin(w.as(g), g, "U1", engine.AdminOp{Op: "group_create", Kind: "group", Title: "x", Chat: chat})
		if chat == "" && res.State != app.PendingApproval || chat != "" && app.Code(err) != "invalid_request" || w.eng.LastAdmin.Op != "" {
			t.Errorf("chat %q: %s %v, the engine did %q", chat, res.State, err, w.eng.LastAdmin.Op)
		}
	}
}

func TestAnAccessCannotWidenTheFolderItGoesBy(t *testing.T) {
	ops := map[string]engine.AdminOp{
		"add a chat":                {Op: "folder_edit", FolderID: 2, Chats: []string{"user:777"}},
		"rename it":                 {Op: "folder_edit", FolderID: 2, Title: "Play"},
		"delete it":                 {Op: "folder_delete", FolderID: 2},
		"make another one":          {Op: "folder_create", Title: " work", Chats: []string{"user:777"}},
		"give another one its name": {Op: "folder_edit", FolderID: 3, Title: "WORK"},
	}
	g := policy.Grant{Name: "x", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeAdmin, policy.ScopeSend}, SendTo: []string{"folder:Work"}}
	free := g
	free.SendTo = []string{"user:502"}
	for name, op := range ops {
		w := sendWorld(t)
		w.eng.FolderList = []engine.Folder{{ID: 2, Title: "Work", Include: []string{"user:502"}}, {ID: 3, Title: "Play"}}
		if _, err := w.svc.Admin(w.as(g), g, "U1", op); app.Code(err) != "forbidden" || w.eng.LastAdmin.Op != "" {
			t.Errorf("%s: %v", name, err)
		}
	}
	w := sendWorld(t)
	w.eng.FolderList = []engine.Folder{{ID: 2, Title: "Work"}, {ID: 3, Title: "Play"}}
	if _, err := w.svc.Admin(w.as(g), g, "U1", engine.AdminOp{Op: "folder_edit", FolderID: 3, Chats: []string{"user:501"}}); err != nil {
		t.Errorf("another folder: %v", err)
	}
	if _, err := w.svc.Admin(w.as(free), free, "U1", ops["add a chat"]); err != nil {
		t.Errorf("a folder that no access goes by: %v", err)
	}
}

// A download belongs to the chat it came from. Another access of the account
// that cannot read that chat cannot send it on.
func TestAnotherAccessCannotSendOnADownload(t *testing.T) {
	w, _ := fileSendWorld(t)
	saved, err := w.svc.DownloadFile(ctx, fetcher, "U1", "user:501", 9)
	if err != nil {
		t.Fatal(err)
	}
	path, err := filepath.Rel(filepath.Join(w.svc.FilesDir, "T1", "U1"), saved.Path)
	if err != nil {
		t.Fatal(err)
	}
	other := filer
	other.ReadChats = []string{"user:503"}
	if _, err := w.svc.ChatSendFile(ctx, other, "U1", "user:502", app.FileSendRequest{Path: path}); app.Code(err) != "forbidden" || w.eng.Calls["upload"] != 0 {
		t.Errorf("an access that cannot read the chat: %v, %d uploads", err, w.eng.Calls["upload"])
	}
	if _, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", app.FileSendRequest{Path: path}); err != nil {
		t.Errorf("one that can: %v", err)
	}
	if _, err := os.Stat(saved.Path); err != nil {
		t.Error(err)
	}
}

// A folder that takes in chats by kind leaves out the muted, the archived or the
// read ones. Whoever can unmute a chat puts it in.
func TestAnAccessCannotMoveAChatIntoTheFolderItGoesBy(t *testing.T) {
	g := writing("U1", "chat:601")
	g.SendTo = []string{"folder:Work"}
	for name, c := range map[string]struct {
		run    write
		folder engine.Folder
	}{
		"unmute":    {organizing(engine.Unmute), engine.Folder{Groups: true, ExcludeMuted: true}},
		"unarchive": {organizing(engine.Unarchive), engine.Folder{Groups: true, ExcludeArchived: true}},
		"mark": {func(w *world, ctx context.Context, g policy.Grant, to target) error {
			_, err := w.svc.ChatMark(ctx, g, to.account, to.chat, app.MarkRequest{As: "unread"})
			return err
		}, engine.Folder{Groups: true, ExcludeRead: true}},
	} {
		for _, inUse := range []bool{true, false} {
			w := sendWorld(t)
			c.folder.ID, c.folder.Title = 2, "Work"
			if !inUse {
				c.folder.Title = "Play"
			}
			w.eng.FolderList = []engine.Folder{c.folder}
			err := c.run(w, w.as(g), g, target{"U1", "chat:601", 0})
			if inUse && app.Code(err) != "forbidden" || !inUse && err != nil {
				t.Errorf("%s, the folder in use %v: %v", name, inUse, err)
			}
		}
	}
}

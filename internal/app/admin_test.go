package app_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

var admin = policy.Grant{Name: "admin", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeAdmin, policy.ScopeSend},
	SendTo: []string{"chat:601", "user:501"}}

func TestAdminNeedsItsScopeAndTheSendList(t *testing.T) {
	w := sendWorld(t)
	plain := admin
	plain.Scopes = []string{policy.ScopeChats, policy.ScopeSend}
	if _, err := w.svc.Admin(ctx, plain, "U1", engine.AdminOp{Op: "members", Chat: "chat:601"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("without the admin scope: %v", err)
	}
	if _, err := w.svc.Admin(ctx, admin, "U1", engine.AdminOp{Op: "members", Chat: "chat:999"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a chat off the send list: %v", err)
	}
	res, err := w.svc.Admin(ctx, admin, "U1", engine.AdminOp{Op: "members", Chat: "chat:601"})
	if err != nil || len(res.Items) != 1 || res.State != "done" {
		t.Fatalf("members: %+v %v", res, err)
	}
	for name, op := range map[string]engine.AdminOp{
		"a group as user":    {Op: "ban", Chat: "chat:601", User: "chat:5"},
		"no title":           {Op: "group_create", Kind: "supergroup"},
		"a bad kind":         {Op: "group_create", Title: "x", Kind: "club"},
		"a bad phone":        {Op: "contact_add", Phone: "call me"},
		"an odd slow mode":   {Op: "slow_mode", Chat: "chat:601", Seconds: 7},
		"a stranger":         {Op: "group_create", Title: "x", Kind: "group", Users: []string{"user:777"}},
		"an unknown op":      {Op: "self_destruct"},
		"the main folder":    {Op: "folder_delete", FolderID: 0},
		"a topic without id": {Op: "topic_close", Chat: "chat:601"},
	} {
		if _, err := w.svc.Admin(ctx, admin, "U1", op); app.Code(err) != "invalid_request" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if res, err := w.svc.Admin(ctx, admin, "U1", engine.AdminOp{Op: "invite_create", Chat: "chat:601", Request: true}); err != nil || res.Link == "" {
		t.Errorf("invite: %+v %v", res, err)
	}
}

func TestAnAdminWriteCanWaitForTheOwner(t *testing.T) {
	w, f, _ := approvalWorld(t)
	g := admin
	g.Approve = []string{"admin"}
	res, err := w.svc.Admin(w.as(g), g, "U1", engine.AdminOp{Op: "profile_set", About: "Building Gramux"})
	if err != nil || res.State != "pending_approval" || w.eng.LastAdmin.Op != "" {
		t.Fatalf("parked: %+v %v", res, err)
	}
	// Reading is never gated.
	if res, err := w.svc.Admin(w.as(g), g, "U1", engine.AdminOp{Op: "sessions"}); err != nil || res.State != "done" {
		t.Errorf("sessions: %+v %v", res, err)
	}
	w.svc.HandlePress(ctx, cardBot, cardPress(t, f, true))
	if w.eng.LastAdmin.Op != "profile_set" || w.eng.LastAdmin.About != "Building Gramux" {
		t.Errorf("after approval: %+v", w.eng.LastAdmin)
	}
	st, _ := w.svc.ApprovalStatus(w.as(g), g, res.ApprovalID, 0)
	if st.State != approval.Done {
		t.Errorf("state: %+v", st)
	}
}

func TestForwardCanCopy(t *testing.T) {
	w := sendWorld(t)
	g := policy.Grant{Name: "f", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeChats, policy.ScopeRead, policy.ScopeSend},
		ReadChats: []string{"user:501"}, SendTo: []string{"user:502"}}
	if _, err := w.svc.ChatForward(ctx, g, "U1", "user:502", app.ForwardRequest{From: "user:501", IDs: []int{10}, Copy: true, IdempotencyKey: "c1"}); err != nil {
		t.Fatal(err)
	}
	if w.eng.Calls["copy"] != 1 {
		t.Errorf("copied %d times", w.eng.Calls["copy"])
	}
}

func TestExtrasAreCheckedAndCounted(t *testing.T) {
	w := sendWorld(t)
	for name, op := range map[string]engine.AdminOp{
		"no set":          {Op: "sticker_send", Chat: "chat:601"},
		"no story file":   {Op: "story_post"},
		"an odd who":      {Op: "story_post", Data: "eA==", Name: "a.jpg", Value: "aliens"},
		"bad privacy":     {Op: "privacy_set", Key: "last_seen", Value: "some"},
		"empty privacy":   {Op: "privacy_set", Key: "last_seen"},
		"a bad session":   {Op: "session_end", Session: "abc"},
		"a bad exception": {Op: "privacy_set", Key: "bio", Allow: []string{"bob"}},
	} {
		if _, err := w.svc.Admin(ctx, admin, "U1", op); app.Code(err) != "invalid_request" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if res, err := w.svc.Admin(ctx, admin, "U1", engine.AdminOp{Op: "sticker_send", Chat: "chat:601", Set: "Animals", Emoji: "🐱"}); err != nil || res.State != "done" {
		t.Errorf("sticker: %+v %v", res, err)
	}
	if res, err := w.svc.Admin(ctx, admin, "U1", engine.AdminOp{Op: "privacy_set", Key: "last_seen", Disallow: []string{"user:501"}}); err != nil || w.eng.LastAdmin.Disallow[0] != "user:501" {
		t.Errorf("privacy: %+v %v", res, err)
	}
}

// Only looking at stories and sending a sticker make sense in a chat with
// one person; every other operation of a chat is a group's.
func TestAGroupOperationOnAPersonIsRejected(t *testing.T) {
	w := sendWorld(t)
	rejected := 0
	for _, name := range app.ChatAdminOpsForTest() {
		op := engine.AdminOp{Op: name, Chat: "user:501", User: "user:502", Title: "x", TopicID: 5, Set: "Animals", Link: "https://t.me/+x"}
		_, err := w.svc.Admin(ctx, admin, "U1", op)
		if slices.Contains([]string{"stories", "sticker_send"}, name) {
			if err != nil {
				t.Errorf("%s in a chat with a person: %v", name, err)
			}
			continue
		}
		if app.Code(err) != "rejected" || w.eng.Calls["admin:"+name] != 0 {
			t.Errorf("%s on a person: %v, %d calls", name, err, w.eng.Calls["admin:"+name])
		}
		rejected++
	}
	if rejected < 18 {
		t.Errorf("only %d operations were tried", rejected)
	}
	// Nobody is asked to approve what cannot be done.
	w2, f, _ := approvalWorld(t)
	g := admin
	g.Approve = []string{"admin"}
	if _, err := w2.svc.Admin(ctx, g, "U1", engine.AdminOp{Op: "ban", Chat: "user:501", User: "user:502"}); app.Code(err) != "rejected" {
		t.Errorf("a ban that waits for approval: %v", err)
	}
	if n, text := f.sent(); n != 0 {
		t.Errorf("a card was sent: %s", strings.TrimSpace(text))
	}
}

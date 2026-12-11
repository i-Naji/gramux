package app_test

import (
	"errors"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
)

var admin = app.Grant{Name: "admin", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{app.ScopeChats, app.ScopeAdmin, app.ScopeSend},
	SendTo: []string{"chat:601", "user:501"}}

func TestAdminNeedsItsScopeAndTheSendList(t *testing.T) {
	w := sendWorld(t)
	plain := admin
	plain.Scopes = []string{app.ScopeChats, app.ScopeSend}
	if _, err := w.svc.Admin(ctx, plain, "U1", engine.AdminOp{Op: "members", Chat: "chat:601"}); !errors.Is(err, app.ErrForbidden) {
		t.Errorf("without the admin scope: %v", err)
	}
	if _, err := w.svc.Admin(ctx, admin, "U1", engine.AdminOp{Op: "members", Chat: "chat:999"}); !errors.Is(err, app.ErrForbidden) {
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

func TestForwardCanCopy(t *testing.T) {
	w := sendWorld(t)
	g := app.Grant{Name: "f", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{app.ScopeChats, app.ScopeRead, app.ScopeSend},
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

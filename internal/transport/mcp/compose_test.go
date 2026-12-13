package mcpapi_test

import (
	"context"
	"encoding/base64"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/media/mediatest"
	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func TestAnAgentComposes(t *testing.T) {
	w := New(t)
	w.Service.Pause = func(context.Context, time.Duration) error { return nil }
	offered, agents := toolNames(t, w, OwnerToken), toolNames(t, w, AgentToken)
	for _, tool := range strings.Fields("location_send contact_send dice_send scheduled_list scheduled_change drafts_list draft_save draft_clear " +
		"show_typing unpin_all poll_close poll_voters link_preview messages_translate") {
		if !slices.Contains(offered, tool) {
			t.Errorf("%s is not offered to the owner", tool)
		}
		if slices.Contains(agents, tool) {
			t.Errorf("%s is offered to a research-only caller", tool)
		}
	}
	// Inline bots need the interact scope, which the owner's token here
	// lacks, besides send, which the talker lacks.
	for _, token := range []string{OwnerToken, TalkerToken} {
		if names := toolNames(t, w, token); slices.Contains(names, "inline_query") || slices.Contains(names, "inline_send") {
			t.Errorf("inline tools are offered to a token with one of the two scopes: %v", names)
		}
	}
	due := w.Service.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	const chat = "user:502"
	owner := w.Grants[OwnerToken]
	owner.ReadChats = append(slices.Clone(owner.ReadChats), chat)
	w.Grants[OwnerToken] = owner
	s := connect(t, w, OwnerToken)
	for _, c := range []struct {
		tool     string
		args     map[string]any
		ask, has string
	}{
		{"send", map[string]any{"chat": chat, "text": "good morning", "send_at": due}, "", `"scheduled_for":"` + due},
		{"poll_send", map[string]any{"chat": chat, "question": "Lunch?", "options": []string{"a", "b"}, "send_at": due}, "", `"scheduled_for":"` + due},
		{"file_send", map[string]any{"chat": chat, "data": base64.StdEncoding.EncodeToString(mediatest.Voice(time.Second)), "name": "a.ogg", "as": "voice", "send_at": due}, "", `"scheduled_for":"` + due},
		{"album_send", map[string]any{"chat": chat, "files": []map[string]any{{"data": "eA==", "name": "a"}, {"data": "eA==", "name": "b"}}, "send_at": due}, "", `"scheduled_for":"` + due},
		{"location_send", map[string]any{"chat": chat, "lat": 35.7, "long": 51.4, "title": "Cafe", "address": "1 Main St", "send_at": due}, "", `"scheduled_for":"` + due},
		{"contact_send", map[string]any{"chat": chat, "phone": "+15550001", "first_name": "Al"}, "", `"state":"done"`},
		{"dice_send", map[string]any{"chat": chat, "emoji": "🎯"}, "", `"value":5`},
		{"table_send", map[string]any{"chat": chat, "tables": []map[string]any{{"title": "T", "columns": []string{"A"}, "rows": [][]string{{"1"}}}}}, "", `"state":"done"`},
		{"scheduled_list", map[string]any{"chat": chat}, "scheduled user:502 ", "good morning"},
		{"scheduled_change", map[string]any{"chat": chat, "message_ids": []int{3}, "do": "send_now"}, "scheduled now user:502 [3]", `"sent"`},
		{"drafts_list", map[string]any{}, "", `"drafts":[]`},
		{"draft_save", map[string]any{"chat": chat, "text": "dear Bob", "replace": true}, `draft user:502 "dear Bob" 0`, `"saved"`},
		{"draft_clear", map[string]any{"chat": chat}, `draft user:502 "" 0`, `"cleared"`},
		{"show_typing", map[string]any{"chat": chat, "seconds": 2}, "", `"shown"`},
		{"unpin_all", map[string]any{"chat": chat}, "unpin all user:502 ", `"unpinned"`},
		{"poll_close", map[string]any{"chat": chat, "message_id": 20}, "close user:502 20", `"closed"`},
		{"poll_voters", map[string]any{"chat": "user:501", "message_id": 20}, `voters user:501 20 "" 50`, `"options":[1]`},
		{"link_preview", map[string]any{"url": "https://example.org/"}, "", "A title"},
		{"messages_translate", map[string]any{"chat": "user:501", "message_ids": []int{5}, "to": "en"}, "translate user:501 [5] en", "en of 5"},
	} {
		w.Engine.LastAsk = ""
		c.args["account"] = "U1"
		_, res := call(t, s, c.tool, c.args)
		if res.IsError || !strings.Contains(text(res), c.has) || (c.ask != "" && w.Engine.LastAsk != c.ask) {
			t.Errorf("%s: %s\nasked %q, want %q", c.tool, text(res), w.Engine.LastAsk, c.ask)
		}
	}
	if place := w.Engine.LastCard; place.Dice != "🎯" {
		t.Errorf("the last card was %+v", place)
	}
	w.Grants["inline"] = w.Grants[OwnerToken]
	g := w.Grants["inline"]
	g.Scopes, g.Bots = append(slices.Clone(g.Scopes), "interact"), []string{"@shop_bot"}
	w.Grants["inline"] = g
	s = connect(t, w, "inline")
	if _, res := call(t, s, "inline_query", map[string]any{"account": "U1", "chat": chat, "bot": "@shop_bot", "query": "cats"}); res.IsError || !strings.Contains(text(res), `"a1"`) {
		t.Errorf("inline_query: %s", text(res))
	}
	if _, res := call(t, s, "inline_send", map[string]any{"account": "U1", "chat": chat, "bot": "@shop_bot", "query": "cats", "result_id": "a1", "title": "Cat"}); res.IsError || !strings.Contains(text(res), `"done"`) {
		t.Errorf("inline_send: %s", text(res))
	}
}

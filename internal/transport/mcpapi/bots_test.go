package mcpapi_test

import (
	"sort"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func toolNames(t testing.TB, w *World, token string) []string {
	t.Helper()
	list, err := connect(t, w, token).ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	return names
}

func TestBotToolsAreListedOnlyForACallerWhoMayTalkToBots(t *testing.T) {
	w := New(t)
	if got := strings.Join(toolNames(t, w, TalkerToken), " "); got != "access audit bot_press bot_read bot_send bot_start" {
		t.Errorf("tools of a caller with only the interact scope: %s", got)
	}
	for _, name := range toolNames(t, w, OwnerToken) {
		if strings.HasPrefix(name, "bot_") {
			t.Errorf("a caller without the interact scope is offered %s", name)
		}
	}
}

func pick(t *testing.T, res map[string]any, text string) map[string]any {
	t.Helper()
	msgs, _ := res["messages"].([]any)
	for _, m := range msgs {
		msg := m.(map[string]any)
		rows, _ := msg["buttons"].([]any)
		for _, row := range rows {
			for _, b := range row.([]any) {
				if btn := b.(map[string]any); btn["text"] == text {
					return map[string]any{
						"account": "U1", "bot": "@shop_bot", "message_id": msg["id"],
						"row": btn["row"], "column": btn["column"], "expect_text": text,
					}
				}
			}
		}
	}
	t.Fatalf("no button %q in %v", text, res)
	return nil
}

func TestAnAgentWorksABotsMenuThroughTheTools(t *testing.T) {
	w := New(t)
	s := connect(t, w, TalkerToken)
	chat := map[string]any{"account": "U1", "bot": "@shop_bot"}
	started, res := call(t, s, "bot_start", chat)
	if res.IsError || started["state"] != "done" {
		t.Fatalf("bot_start: %s", text(res))
	}
	menu, res := call(t, s, "bot_press", pick(t, started, "Plans"))
	if res.IsError {
		t.Fatalf("bot_press Plans: %s", text(res))
	}
	order, res := call(t, s, "bot_press", pick(t, menu, "3 months"))
	answer, _ := order["answer"].(map[string]any)
	if res.IsError || answer["text"] != "Order created" {
		t.Fatalf("bot_press 3 months: %s", text(res))
	}
	sent, res := call(t, s, "bot_send", map[string]any{"account": "U1", "bot": "@shop_bot", "text": "Cancel order"})
	if res.IsError || !strings.Contains(text(res), "Order cancelled.") {
		t.Fatalf("bot_send: %s %v", text(res), sent)
	}
	view, res := call(t, s, "bot_read", map[string]any{"account": "U1", "bot": "@shop_bot", "limit": 3})
	if msgs, _ := view["messages"].([]any); res.IsError || len(msgs) != 3 {
		t.Fatalf("bot_read: %s", text(res))
	}
	if n := w.Engine.BotChat(engine.Account{Tenant: "T1", User: "U1"}).Orders(); n != 1 {
		t.Errorf("the bot took %d orders, want 1", n)
	}
}

func TestABotToolCallIsBoundToTheCallersGrant(t *testing.T) {
	w := New(t)
	s := connect(t, w, TalkerToken)
	for name, args := range map[string]map[string]any{
		"another bot":     {"account": "U1", "bot": "@other_bot"},
		"another account": {"account": "U2", "bot": "@shop_bot"},
	} {
		if _, res := call(t, s, "bot_start", args); !res.IsError || !strings.HasPrefix(text(res), "forbidden") {
			t.Errorf("%s: %s, want forbidden", name, text(res))
		}
	}
	// A link is shown and cannot be pressed; a missing field is named.
	started, _ := call(t, s, "bot_start", map[string]any{"account": "U1", "bot": "@shop_bot"})
	if _, res := call(t, s, "bot_press", pick(t, started, "Website")); !res.IsError || !strings.HasPrefix(text(res), "rejected") {
		t.Errorf("pressing a link: %s, want rejected", text(res))
	}
	if _, res := call(t, s, "bot_send", map[string]any{"account": "U1", "bot": "@shop_bot", "text": " "}); !res.IsError || !strings.HasPrefix(text(res), "invalid_request: text") {
		t.Errorf("an empty text: %s", text(res))
	}
	if n := len(w.Engine.BotChat(engine.Account{Tenant: "T2", User: "U2"}).Messages()); n != 0 {
		t.Errorf("U2's chat has %d messages", n)
	}
}

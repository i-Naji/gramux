package mcpapi_test

import (
	"slices"
	"strings"
	"testing"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func TestAnAgentSearchesAListedChat(t *testing.T) {
	w := New(t)
	for _, tool := range []string{"search", "search_global"} {
		if slices.Contains(toolNames(t, w, AgentToken), tool) {
			t.Errorf("%s is offered without the read scope", tool)
		}
	}
	s := connect(t, w, OwnerToken)
	view, res := call(t, s, "search", map[string]any{"account": "U1", "chat": "user:501", "q": "message", "limit": 2})
	if msgs, _ := view["messages"].([]any); res.IsError || len(msgs) != 2 || view["next_before_id"] == nil {
		t.Fatalf("search: %s", text(res))
	}
	if _, res := call(t, s, "search", map[string]any{"account": "U1", "chat": "user:502", "q": "x"}); !res.IsError || !strings.HasPrefix(text(res), "forbidden") {
		t.Errorf("a chat not on the list: %s", text(res))
	}
	found, res := call(t, s, "search_global", map[string]any{"account": "U1", "q": "message", "kind": "user"})
	msgs, _ := found["messages"].([]any)
	if res.IsError || len(msgs) == 0 || w.Engine.LastGlobal.Kind != "user" {
		t.Fatalf("search_global: %s", text(res))
	}
	for _, m := range msgs {
		if m.(map[string]any)["chat"] != "user:501" {
			t.Errorf("a message from a chat off the list: %v", m)
		}
	}
}

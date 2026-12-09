package mcpapi_test

import (
	"slices"
	"strings"
	"testing"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func TestAnAgentReadsTheInboxAndMarksAChat(t *testing.T) {
	w := New(t)
	for _, tool := range []string{"inbox", "chat_mark"} {
		if slices.Contains(toolNames(t, w, AgentToken), tool) {
			t.Errorf("%s is offered to a caller without the scope", tool)
		}
	}
	s := connect(t, w, OwnerToken)
	view, res := call(t, s, "inbox", map[string]any{"account": "U1", "muted": true})
	if chats, _ := view["chats"].([]any); res.IsError || len(chats) != 2 {
		t.Fatalf("inbox: %s", text(res))
	}
	if _, res := call(t, s, "chat_mark", map[string]any{"account": "U1", "chat": "user:501", "as": "unread"}); res.IsError || w.Engine.LastMark != "user:501 unread" {
		t.Fatalf("chat_mark: %s", text(res))
	}
	if _, res := call(t, s, "chat_mark", map[string]any{"account": "U1", "chat": "user:502", "as": "read"}); !res.IsError || !strings.HasPrefix(text(res), "forbidden") {
		t.Errorf("a chat not on the list: %s", text(res))
	}
}

package mcpapi_test

import (
	"slices"
	"testing"
	"time"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func TestAnAgentWaitsForAReply(t *testing.T) {
	w := New(t)
	if slices.Contains(toolNames(t, w, AgentToken), "wait") {
		t.Error("wait is offered without the read scope")
	}
	s := connect(t, w, OwnerToken)
	view, res := call(t, s, "wait", map[string]any{"account": "U1", "chat": "user:501", "after_id": 10, "wait_seconds": 9})
	if msgs, _ := view["messages"].([]any); res.IsError || len(msgs) != 2 || w.Engine.LastWait != 9*time.Second {
		t.Fatalf("wait: %s", text(res))
	}
}

package mcpapi_test

import (
	"slices"
	"testing"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func TestAnAgentChangesMessages(t *testing.T) {
	w := New(t)
	for _, tool := range []string{"message_edit", "message_forward", "message_react", "message_delete"} {
		if slices.Contains(toolNames(t, w, AgentToken), tool) {
			t.Errorf("%s is offered to a caller without the scope", tool)
		}
	}
	sender := toolNames(t, w, SenderToken)
	if slices.Contains(sender, "message_delete") {
		t.Error("message_delete is offered without the delete scope")
	}
	if slices.Contains(sender, "message_forward") {
		t.Error("message_forward is offered without the read scope")
	}
	if !slices.Contains(sender, "message_edit") {
		t.Error("message_edit is not offered with the send scope")
	}
	s := connect(t, w, OwnerToken)
	sent, res := call(t, s, "send", map[string]any{"account": "U1", "chat": "user:502", "text": "hi", "reply_to": 20, "idempotency_key": "k"})
	if res.IsError || w.Engine.LastReply != 20 {
		t.Fatalf("send with reply_to: %s", text(res))
	}
	id := sent["message_id"]
	if _, res := call(t, s, "message_edit", map[string]any{"account": "U1", "chat": "user:502", "message_id": id, "text": "hello"}); res.IsError {
		t.Errorf("message_edit: %s", text(res))
	}
	if _, res := call(t, s, "message_react", map[string]any{"account": "U1", "chat": "user:502", "message_id": 20, "emoji": "❤"}); res.IsError || w.Engine.LastReaction != "user:502 20 ❤" {
		t.Errorf("message_react: %s", text(res))
	}
	if out, res := call(t, s, "message_forward", map[string]any{"account": "U1", "chat": "user:502", "from": "user:501", "message_ids": []int{10, 11}, "idempotency_key": "f"}); res.IsError || len(out["message_ids"].([]any)) != 2 {
		t.Errorf("message_forward: %s", text(res))
	}
	if _, res := call(t, s, "message_delete", map[string]any{"account": "U1", "chat": "user:502", "message_ids": []any{id}}); res.IsError {
		t.Errorf("message_delete: %s", text(res))
	}
}

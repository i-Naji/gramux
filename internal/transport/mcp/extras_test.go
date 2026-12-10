package mcpapi_test

import (
	"encoding/base64"
	"slices"
	"testing"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func TestAnAgentUsesTheRest(t *testing.T) {
	w := New(t)
	tools := []string{"message_pin", "pinned_list", "message_context", "wait_all", "poll_send", "poll_vote", "chat_organize", "voice_transcribe", "album_send"}
	for _, tool := range tools {
		if slices.Contains(toolNames(t, w, AgentToken), tool) {
			t.Errorf("%s is offered to a caller without the scope", tool)
		}
	}
	if slices.Contains(toolNames(t, w, SenderToken), "chat_organize") {
		t.Error("chat_organize is offered without the organize scope")
	}
	s := connect(t, w, OwnerToken)
	jpeg := base64.StdEncoding.EncodeToString([]byte{0xff, 0xd8, 0xff, 0xe0})
	for _, c := range []struct {
		tool string
		args map[string]any
		ok   func(out map[string]any) bool
	}{
		{"message_pin", map[string]any{"chat": "user:502", "message_id": 20}, func(map[string]any) bool { return w.Engine.LastPin == "user:502 20 pin" }},
		{"pinned_list", map[string]any{"chat": "user:501"}, func(o map[string]any) bool { return o["chat"] == "user:501" }},
		{"message_context", map[string]any{"chat": "user:501", "message_id": 9, "around": 1}, func(o map[string]any) bool { return len(o["messages"].([]any)) == 3 }},
		{"wait_all", map[string]any{"wait_seconds": 3}, func(o map[string]any) bool { return len(o["messages"].([]any)) == 1 }},
		{"poll_send", map[string]any{"chat": "user:502", "question": "Lunch?", "options": []string{"a", "b"}, "idempotency_key": "p"}, func(o map[string]any) bool { return o["state"] == "done" }},
		{"poll_vote", map[string]any{"chat": "user:502", "message_id": 20, "options": []int{1}}, func(map[string]any) bool { return w.Engine.LastVote == "user:502 [1]" }},
		{"chat_organize", map[string]any{"chat": "user:501", "do": "mute"}, func(map[string]any) bool { return w.Engine.LastOrganize == "user:501 mute for ever" }},
		{"voice_transcribe", map[string]any{"chat": "user:501", "message_id": 8}, func(o map[string]any) bool { return o["text"] == "hello from a voice note" }},
		{"album_send", map[string]any{"chat": "user:502", "files": []map[string]any{{"data": jpeg, "name": "a.jpg"}, {"data": jpeg, "name": "b.jpg"}}, "caption": "two"},
			func(o map[string]any) bool { return len(o["message_ids"].([]any)) == 2 }},
	} {
		c.args["account"] = "U1"
		out, res := call(t, s, c.tool, c.args)
		if res.IsError || !c.ok(out) {
			t.Errorf("%s: %s", c.tool, text(res))
		}
	}
}

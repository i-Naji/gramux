package mcpapi_test

import (
	"slices"
	"strings"
	"testing"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func TestAnAgentCountsTheAccountsChats(t *testing.T) {
	w := New(t)
	if slices.Contains(toolNames(t, w, AgentToken), "chats") || slices.Contains(toolNames(t, w, TalkerToken), "chats") {
		t.Error("chats is offered without the chats scope")
	}
	s := connect(t, w, OwnerToken)
	page, res := call(t, s, "chats", map[string]any{"account": "U1", "kind": "user"})
	counts, _ := page["counts"].(map[string]any)
	if res.IsError || counts["user"] != float64(2) || len(page["chats"].([]any)) != 2 {
		t.Fatalf("chats: %s", text(res))
	}
	if _, res := call(t, s, "chats", map[string]any{"account": "U1", "kind": "friends"}); !res.IsError || !strings.HasPrefix(text(res), "invalid_request: kind") {
		t.Errorf("an unknown kind: %s", text(res))
	}
}

func TestAnAgentReadsAListedChat(t *testing.T) {
	w := New(t)
	if slices.Contains(toolNames(t, w, AgentToken), "read") {
		t.Error("read is offered without the read scope")
	}
	s := connect(t, w, OwnerToken)
	view, res := call(t, s, "read", map[string]any{"account": "U1", "chat": "user:501", "limit": 2})
	if msgs, _ := view["messages"].([]any); res.IsError || len(msgs) != 2 {
		t.Fatalf("read: %s", text(res))
	}
	if _, res := call(t, s, "read", map[string]any{"account": "U1", "chat": "user:502"}); !res.IsError || !strings.HasPrefix(text(res), "forbidden") {
		t.Errorf("a chat not on the list: %s", text(res))
	}
}

func TestAnAgentDownloadsAFile(t *testing.T) {
	w := New(t)
	if slices.Contains(toolNames(t, w, AgentToken), "download") {
		t.Error("download is offered without the files scope")
	}
	s := connect(t, w, OwnerToken)
	saved, res := call(t, s, "download", map[string]any{"account": "U1", "chat": "user:501", "message_id": 9})
	if res.IsError || saved["path"] == "" || saved["size"] != float64(3000) {
		t.Fatalf("download: %s", text(res))
	}
}

func TestAnAgentSendsToAListedChat(t *testing.T) {
	w := New(t)
	if slices.Contains(toolNames(t, w, AgentToken), "send") {
		t.Error("send is offered without the send scope")
	}
	s := connect(t, w, OwnerToken)
	res, call0 := call(t, s, "send", map[string]any{"account": "U1", "chat": "user:502", "text": "hi Bob", "idempotency_key": "k"})
	if call0.IsError || res["state"] != "done" {
		t.Fatalf("send: %s", text(call0))
	}
	if _, r := call(t, s, "send", map[string]any{"account": "U1", "chat": "user:501", "text": "hi"}); !r.IsError || !strings.HasPrefix(text(r), "forbidden") {
		t.Errorf("a chat not on the list: %s", text(r))
	}
}

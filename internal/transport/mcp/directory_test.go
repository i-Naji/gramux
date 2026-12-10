package mcpapi_test

import (
	"slices"
	"testing"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func TestAnAgentFindsPeopleAndChats(t *testing.T) {
	w := New(t)
	for _, tool := range []string{"contacts_list", "find", "username_resolve"} {
		if slices.Contains(toolNames(t, w, AgentToken), tool) {
			t.Errorf("%s is offered to a caller without the scope", tool)
		}
	}
	chatsOnly := toolNames(t, w, ChatsToken)
	if slices.Contains(chatsOnly, "contacts_list") || !slices.Contains(chatsOnly, "find") {
		t.Errorf("tools of a caller with the chats scope only: %v", chatsOnly)
	}
	s := connect(t, w, OwnerToken)
	if out, res := call(t, s, "contacts_list", map[string]any{"account": "U1"}); res.IsError || len(out["contacts"].([]any)) != 2 {
		t.Errorf("contacts_list: %s", text(res))
	}
	if out, res := call(t, s, "find", map[string]any{"account": "U1", "q": "news"}); res.IsError || len(out["chats"].([]any)) == 0 {
		t.Errorf("find: %s", text(res))
	}
	if out, res := call(t, s, "username_resolve", map[string]any{"account": "U1", "username": "@news_channel"}); res.IsError || out["id"] != "channel:900" {
		t.Errorf("username_resolve: %s", text(res))
	}
}

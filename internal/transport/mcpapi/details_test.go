package mcpapi_test

import (
	"slices"
	"strings"
	"testing"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func TestAnAgentLooksCloser(t *testing.T) {
	w := New(t)
	all := []string{"thread_read", "topics_list", "chat_info", "profile_photos", "profile_photo_save", "common_chats", "message_readers",
		"message_reactions", "unseen_list", "posts_search", "saved_chats", "saved_read", "chat_export"}
	offered, agents := toolNames(t, w, OwnerToken), toolNames(t, w, AgentToken)
	for _, tool := range all {
		if !slices.Contains(offered, tool) {
			t.Errorf("%s is not offered to the owner", tool)
		}
		if slices.Contains(agents, tool) {
			t.Errorf("%s is offered to a research-only caller", tool)
		}
	}
	owner := w.Grants[OwnerToken]
	owner.ReadChats = append(slices.Clone(owner.ReadChats), "channel:790") // where the comments are
	w.Grants[OwnerToken] = owner
	s := connect(t, w, OwnerToken)
	const chat = "user:501"
	for _, c := range []struct {
		tool string
		args map[string]any
		ask  string // what the engine was asked
		has  string // in the answer
	}{
		{"thread_read", map[string]any{"chat": chat, "message_id": 11, "before_id": 60, "limit": 5}, "thread user:501 11 before 60 after 0 limit 5", `"channel:790"`},
		{"topics_list", map[string]any{"chat": chat, "q": "pla"}, `topics user:501 "pla" "" 50`, `"Plans"`},
		{"chat_info", map[string]any{"chat": chat}, "info user:501 ", `"Gardener"`},
		{"profile_photos", map[string]any{"chat": chat}, "photos user:501 20", `"31"`},
		{"profile_photo_save", map[string]any{"chat": chat, "photo": "31"}, "", "user_501-profile-31-photo.jpg"},
		{"common_chats", map[string]any{"chat": chat, "after": "chat:600"}, `common user:501 "chat:600" 20`, `"Family"`},
		{"message_readers", map[string]any{"chat": chat, "message_id": 5}, "readers user:501 5", `"read"`},
		{"message_reactions", map[string]any{"chat": chat, "message_id": 5}, `reactions user:501 5 "" 50`, "👍"},
		{"unseen_list", map[string]any{"chat": chat, "what": "mentions"}, "unseen user:501 mentions 30", "@me look"},
		{"posts_search", map[string]any{"hashtag": "vpn"}, `posts vpn "" 20`, "https://t.me/open_net/40"},
		{"saved_chats", map[string]any{"chat": chat}, `saved user:501 "" 50`, "Recipes"},
		{"saved_read", map[string]any{"chat": chat, "from": "channel:798"}, "saved from user:501 channel:798 before 0 after 0 limit 20", "a post"},
		{"chat_export", map[string]any{"chat": chat}, "", `"complete":true`},
		{"chat_mark", map[string]any{"chat": chat, "as": "read", "topic_id": 9, "up_to_id": 80}, "topic read user:501 9 to 80", `"topic_id":9`},
	} {
		w.Engine.LastAsk = ""
		c.args["account"] = "U1"
		_, res := call(t, s, c.tool, c.args)
		if res.IsError || !strings.Contains(text(res), c.has) || (c.ask != "" && w.Engine.LastAsk != c.ask) {
			t.Errorf("%s: %s\nasked %q, want %q", c.tool, text(res), w.Engine.LastAsk, c.ask)
		}
	}
}

package mcpapi_test

import (
	"slices"
	"strings"
	"testing"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func TestAnAgentLooksCloser(t *testing.T) {
	w := New(t)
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
		{"thread_read", map[string]any{"chat": chat, "message_id": 11, "before_id": 60, "after_id": 40, "limit": 5000}, "thread user:501 11 before 60 after 40 limit 100", `"channel:790"`},
		{"topics_list", map[string]any{"chat": chat, "q": "pla", "cursor": "go-on"}, `topics user:501 "pla" "go-on" 50`, `"Plans"`},
		{"chat_info", map[string]any{"chat": chat}, "info user:501 ", `"Gardener"`},
		{"profile_photos", map[string]any{"chat": chat}, "photos user:501 20", `"31"`},
		{"profile_photo_save", map[string]any{"chat": chat, "photo": "31"}, "", "user_501-profile-31-photo.jpg"},
		{"common_chats", map[string]any{"chat": chat, "after": "chat:600", "limit": 900}, `common user:501 "chat:600" 100`, `"Family"`},
		{"message_readers", map[string]any{"chat": chat, "message_id": 5}, "readers user:501 5", `"read"`},
		{"message_reactions", map[string]any{"chat": chat, "message_id": 5, "cursor": "x"}, `reactions user:501 5 "x" 50`, "👍"},
		{"unseen_list", map[string]any{"chat": chat, "what": "mentions"}, "unseen user:501 mentions 30", "@me look"},
		{"posts_search", map[string]any{"hashtag": "#vpn", "cursor": "go-on", "limit": 7}, `posts vpn "go-on" 7`, "https://t.me/open_net/40"},
		{"saved_chats", map[string]any{"chat": chat}, `saved user:501 "" 50`, "Recipes"},
		{"saved_read", map[string]any{"chat": chat, "from": "channel:798"}, "saved from user:501 channel:798 before 0 after 0 limit 20", "a post"},
		{"chat_export", map[string]any{"chat": chat}, "", `"complete":true`},
		{"chat_mark", map[string]any{"chat": chat, "as": "read", "topic_id": 9, "up_to_id": 80}, "topic read user:501 9 to 80", `"topic_id":9`},
		{"chat_mark", map[string]any{"chat": chat, "as": "mentions_read"}, "clear user:501 mentions", ""},
		{"chat_mark", map[string]any{"chat": chat, "as": "reactions_read"}, "clear user:501 reactions", ""},
	} {
		w.Engine.LastAsk = ""
		c.args["account"] = "U1"
		_, res := call(t, s, c.tool, c.args)
		if res.IsError || !strings.Contains(text(res), c.has) || (c.ask != "" && w.Engine.LastAsk != c.ask) {
			t.Errorf("%s: %s\nasked %q, want %q", c.tool, text(res), w.Engine.LastAsk, c.ask)
		}
	}
}

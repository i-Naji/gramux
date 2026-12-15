package mcpapi_test

import (
	"strings"
	"testing"
	"time"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

// Each tool hands its arguments to the service and the answer back.
func TestToolsPassArgumentsAndAnswers(t *testing.T) {
	has := func(key string, n int) func(*World, map[string]any) bool {
		return func(_ *World, out map[string]any) bool {
			list, _ := out[key].([]any)
			return len(list) == n
		}
	}
	type args = map[string]any
	for _, c := range []struct {
		tool string
		args args
		ok   func(w *World, out map[string]any) bool
	}{
		{"chats", args{"kind": "user"}, func(w *World, out map[string]any) bool {
			counts, _ := out["counts"].(map[string]any)
			return counts["user"] == float64(2) && has("chats", 2)(w, out)
		}},
		{"read", args{"chat": "user:501", "limit": 2}, has("messages", 2)},
		{"wait", args{"chat": "user:501", "after_id": 10, "wait_seconds": 9}, func(w *World, out map[string]any) bool {
			return has("messages", 2)(w, out) && w.Engine.LastWait == 9*time.Second
		}},
		{"download", args{"chat": "user:501", "message_id": 9}, func(_ *World, out map[string]any) bool {
			return out["path"] != "" && out["size"] == float64(3000)
		}},
		{"send", args{"chat": "user:502", "text": "hi Bob", "idempotency_key": "k"}, func(_ *World, out map[string]any) bool { return out["state"] == "done" }},
		{"contacts_list", args{}, has("contacts", 2)},
		{"find", args{"q": "news"}, func(_ *World, out map[string]any) bool {
			list, _ := out["chats"].([]any)
			return len(list) > 0
		}},
		{"username_resolve", args{"username": "@news_channel"}, func(_ *World, out map[string]any) bool { return out["id"] == "channel:900" }},
		{"inbox", args{"muted": true}, has("chats", 2)},
		{"chat_mark", args{"chat": "user:501", "as": "unread"}, func(w *World, _ map[string]any) bool { return w.Engine.LastMark == "user:501 unread" }},
	} {
		t.Run(c.tool, func(t *testing.T) {
			w := New(t)
			c.args["account"] = "U1"
			if out, res := call(t, connect(t, w, OwnerToken), c.tool, c.args); res.IsError || !c.ok(w, out) {
				t.Errorf("%s", text(res))
			}
		})
	}
}

func TestToolsAnswerARefusalWithItsReason(t *testing.T) {
	s := connect(t, New(t), OwnerToken)
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"chats", map[string]any{"account": "U1", "kind": "friends"}, "invalid_request: kind"},
		{"read", map[string]any{"account": "U1", "chat": "user:502"}, "forbidden"},
		{"send", map[string]any{"account": "U1", "chat": "user:501", "text": "hi"}, "forbidden"},
		{"chat_mark", map[string]any{"account": "U1", "chat": "user:502", "as": "read"}, "forbidden"},
		{"channel_join", map[string]any{"account": "U2", "source": "@a_channel"}, "forbidden"},
		{"channel_join", map[string]any{"account": "U1", "source": "nothing"}, "invalid_request: source"},
	} {
		if _, res := call(t, s, c.tool, c.args); !res.IsError || !strings.HasPrefix(text(res), c.want) {
			t.Errorf("%s %v: %s", c.tool, c.args, text(res))
		}
	}
}

func TestAChannelIsJoinedOnce(t *testing.T) {
	s := connect(t, New(t), OwnerToken)
	joined, res := call(t, s, "channel_join", map[string]any{"account": "U1", "source": "@a_channel"})
	if res.IsError || joined["state"] != "joined" || joined["source"] != "@a_channel" {
		t.Fatalf("channel_join: %s %v", text(res), joined)
	}
	if again, res := call(t, s, "channel_join", map[string]any{"account": "U1", "source": "t.me/a_channel"}); res.IsError || again["state"] != "already_member" {
		t.Errorf("channel_join again: %s", text(res))
	}
}

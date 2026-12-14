package mcpapi_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/audit"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
	. "github.com/i-Naji/gramux/internal/transport/transporttest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// named keeps the names of the use cases that the service logs.
type named struct {
	mu    sync.Mutex
	names []string
}

func (n *named) Enabled(context.Context, slog.Level) bool { return true }
func (n *named) WithAttrs([]slog.Attr) slog.Handler       { return n }
func (n *named) WithGroup(string) slog.Handler            { return n }
func (n *named) Handle(_ context.Context, r slog.Record) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.names = append(n.names, r.Message)
	return nil
}

func (n *named) take() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.names
	n.names = nil
	return out
}

// some is a value for each argument that a tool can need.
var some = map[string]any{
	"chat": "user:502", "from": "user:501", "text": "hi", "message_id": 12, "message_ids": []int{12}, "emoji": "👍", "bot": "@shop_bot", "query": "x", "q": "x",
	"result_id": "a1", "lat": 1, "long": 1, "phone": "+15550001", "first_name": "A", "tables": []any{map[string]any{"columns": []string{"a"}, "rows": [][]string{{"b"}}}},
	"question": "?", "options": []string{"a", "b"}, "files": []any{map[string]any{"data": "eA==", "name": "a"}, map[string]any{"data": "eA==", "name": "b"}},
	"sources": []string{"@a_channel"}, "source": "@a_channel", "start": "2026-12-01T00:00:00Z", "end": "2026-12-08T00:00:00Z", "job_id": "x", "approval_id": "x",
	"as": "read", "url": "https://example.org/", "to": "en", "username": "@alice", "hashtag": "x", "root_id": 1, "what": "mentions", "photo_id": "1", "key": "k",
	"query_id": "7", "results": []any{map[string]any{"title": "a", "text": "b"}}, "user": "user:9", "approve": true, "commands": []any{}, "row": 0, "column": 0, "expect_text": "x",
	"idempotency_key": "k", "name": "x", "photo": "1",
}

func argsOf(t *testing.T, tool *mcp.Tool) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(tool.InputSchema)
	var schema struct{ Required []string }
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{}
	for _, name := range schema.Required {
		if v, ok := some[name]; ok {
			args[name] = v
		} else if name != "op" && name != "do" && name != "account" {
			t.Errorf("%s needs %q, and the test has none", tool.Name, name)
		}
	}
	return args
}

// Every tool goes through the table of operations, and one that says it changes
// something is a write there: so it can be held, it is audited, and it passes
// the gate.
func TestEveryRegisteredToolUsesKnownOperations(t *testing.T) {
	seen := map[string]bool{}
	for _, bot := range []bool{false, true} {
		w := New(t)
		log := &named{}
		w.Service.Log = slog.New(log)
		if bot {
			w.Service.Bots = map[engine.Account]bool{{Tenant: "T1", User: "U1"}: true}
			w.Service.BotStore = botstore.New(w.DB, w.Service.Now)
		}
		w.Grants["every"] = policy.Grant{Name: "every", Tenant: "T1", Accounts: []string{"U1"}, Scopes: slices.DeleteFunc(slices.Clone(policy.Scopes), func(s string) bool { return s == policy.ScopeAccounts }),
			ReadChats: []string{"user:501", "user:502"}, SendTo: []string{"user:501", "user:502"}, Bots: []string{"*"}}
		s, audited := connect(t, w, "every"), 0
		for name, tool := range listed(t, w, "every", "?tools=all") {
			runs := []map[string]any{{}}
			if slices.Contains(requires(tool), "op") {
				// The refusal of one it does not know lists those it does.
				wrong := argsOf(t, tool)
				wrong["op"] = "self_destruct"
				out, res := call(t, s, name, wrong)
				said, _ := out["message"].(string)
				_, ops, ok := strings.Cut(said, "is ")
				if !ok {
					t.Fatalf("%s: %v %s", name, out, text(res))
				}
				runs = nil
				for _, op := range strings.Split(ops, ", ") {
					runs = append(runs, map[string]any{"op": op})
				}
			}
			if slices.Contains(requires(tool), "do") {
				runs = nil
				for _, do := range map[string][]string{"scheduled_change": {"send_now", "delete"}, "chat_organize": {"archive", "unarchive", "mute", "unmute", "pin", "unpin", "leave"}}[name] {
					runs = append(runs, map[string]any{"do": do})
				}
			}
			for _, more := range runs {
				args := argsOf(t, tool)
				maps.Copy(args, more)
				if name == "poll_vote" {
					args["options"] = []int{0} // by number, where a new poll has texts
				}
				log.take()
				_, res := call(t, s, name, args)
				if strings.Contains(text(res), "internal:") {
					t.Errorf("%s %v: %s", name, more, text(res))
				}
				did := log.take()
				entries, err := w.Service.Audit.List(ctx, audit.Query{Limit: 1000})
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range entries[:len(entries)-audited] { // the new ones, which come first
					if strings.HasPrefix(e.Action, "research ") {
						did = append(did, e.Action) // jobs are audited without a line in the log
					}
				}
				audited = len(entries)
				wrote := slices.ContainsFunc(did, app.Audited)
				reads := tool.Annotations != nil && tool.Annotations.ReadOnlyHint
				if op, managed := more["op"]; managed && !wrote {
					reads = slices.Contains([]string{"blocked", "list", "members", "invites", "join_requests", "admin_log", "stories", "stickers", "stars", "gifts", "boosts", "sessions", "privacy"}, op.(string))
				}
				if !reads && !wrote {
					t.Errorf("%s %v changes something and did %q, which are no writes of the table", name, more, did)
				}
				for _, what := range did {
					seen[what] = true
				}
			}
		}
	}
	for _, what := range []string{"chat send", "scheduled send now", "scheduled delete", "chat leave", "admin session_end", "join", "bot press", "join decide", "research start"} {
		if !seen[what] {
			t.Errorf("no tool did %q", what)
		}
	}
}

func requires(tool *mcp.Tool) []string {
	raw, _ := json.Marshal(tool.InputSchema)
	var schema struct{ Required []string }
	_ = json.Unmarshal(raw, &schema)
	return schema.Required
}

// A tool named for one thing is not a way to another.
func TestAManagingToolDoesOnlyItsOwn(t *testing.T) {
	w := New(t)
	w.Grants["manager"] = policy.Grant{Name: "manager", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeAdmin, policy.ScopeSend}, SendTo: []string{"chat:601"}}
	s := connect(t, w, "manager")
	for tool, op := range map[string]string{"contacts_manage": "session_end", "folders_manage": "folder_delete", "chat_manage": "profile_set", "topic_manage": "topic_close",
		"extras_manage": "block", "profile_manage": "group_create"} {
		args := map[string]any{"op": op, "chat": "chat:601"}
		if tool != "chat_manage" && tool != "topic_manage" && tool != "extras_manage" {
			delete(args, "chat")
		}
		if out, res := call(t, s, tool, args); !res.IsError || out["field"] != "op" || w.Engine.LastAdmin.Op != "" {
			t.Errorf("%s did %s: %v", tool, op, out)
		}
	}
}

// A change that waits says so like a send does, so a client can be asked about
// it as well.
func TestEveryToolReportsAWaitingWriteInItsState(t *testing.T) {
	w := gatedWorld(t, false)
	g := w.Grants["gated-token"]
	g.Scopes = []string{policy.ScopeChats, policy.ScopeRead, policy.ScopeSend, policy.ScopeDelete, policy.ScopeAdmin, policy.ScopeOrganize, policy.ScopeJoin, policy.ScopeInteract}
	g.SendTo, g.ReadChats, g.Bots, g.Approve = []string{"user:502", "chat:601"}, []string{"chat:601"}, []string{"*"}, policy.Classes
	w.Grants["gated-token"] = g
	s := connect(t, w, "gated-token")
	for tool, args := range map[string]map[string]any{
		"send": {"chat": "user:502", "text": "x"}, "message_edit": {"chat": "user:502", "message_id": 5, "text": "x"}, "message_delete": {"chat": "user:502", "message_ids": []int{5}},
		"message_react": {"chat": "user:502", "message_id": 5, "emoji": "👍"}, "message_pin": {"chat": "user:502", "message_id": 5}, "unpin_all": {"chat": "user:502"},
		"poll_close": {"chat": "user:502", "message_id": 5}, "scheduled_change": {"chat": "user:502", "message_ids": []int{3}, "do": "delete"},
		"chat_organize": {"chat": "chat:601", "do": "leave"}, "channel_join": {"source": "@a_channel"}, "bot_start": {"bot": "@shop_bot"},
		"contacts_manage": {"op": "block", "user": "user:9"},
	} {
		if out, res := call(t, s, tool, args); res.IsError || out["state"] != "pending_approval" || out["approval_id"] == "" || out["approval_id"] == nil {
			t.Errorf("%s: %v", tool, out)
		}
	}
}

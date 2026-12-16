package mcpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// An agent reads the whole tool list before its first call, so it is
// offered the everyday tools and asks for more in the address: ?tools=all,
// or sets and names, such as ?tools=core,bots,poll_send.

// defaultSet is what is offered without a choice.
const defaultSet = "core"

var sets = map[string][]string{
	defaultSet: {"find", "chats", "read", "search", "send", "wait", "download", "inbox", "audit", "presses", "commands_set", "approval_status", "usage", "notify_owner", "ask_owner", "cancel_ask", "owner_wait", "owner_status"},
	"media":    {"view", "download", "file_send", "album_send", "voice_transcribe", "profile_photos", "profile_photo_save"},
	"manage":   {"chat_mark", "chat_organize", "message_edit", "message_delete", "message_pin", "message_react", "unpin_all", "channel_join", "poll_close"},
	"compose":  {"format_preview", "table_send", "poll_send", "location_send", "contact_send", "dice_send", "draft_save", "draft_clear", "scheduled_change", "message_forward", "file_send"},
	"bots":     {"bot_events", "inline_answer", "join_decide", "bot_start", "bot_read", "bot_send", "bot_press", "inline_query", "inline_send"},
	"admin":    {"contacts_manage", "folders_manage", "chat_manage", "topic_manage", "profile_manage", "extras_manage"},
	"watch":    {"changes", "wait", "wait_all", "inbox", "catch_up", "pending_replies"},
	"research": {"research_start", "research_status", "research_result", "research_cancel", "channel_join", "posts_search"},
}

// everything is the choice of every tool the token allows.
const everything = "all"

// chosen is a choice of tools in one spelling, so that the same choice finds
// the same server. An unknown set or tool is an error.
func chosen(text string) (string, error) {
	if text == "" {
		text = defaultSet
	}
	parts := strings.Split(text, ",")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
		if _, set := sets[parts[i]]; !set && parts[i] != everything && !known(parts[i]) {
			return "", fmt.Errorf("tools: there is no set or tool called %.40q; the sets are core, watch, media, manage, compose, bots, admin, research and all", parts[i])
		}
	}
	if slices.Contains(parts, everything) {
		return everything, nil
	}
	var expanded []string
	for _, p := range parts {
		if group, ok := sets[p]; ok {
			expanded = append(expanded, group...)
		} else {
			expanded = append(expanded, p)
		}
	}
	// Every selection can ask what its token allows.
	parts = append(expanded, "access")
	slices.Sort(parts)
	return strings.Join(slices.Compact(parts), ","), nil
}

// toolbox is a server and the names of its tools.
type toolbox struct {
	*mcp.Server
	// elicit, when set, may turn a result waiting for approval into the
	// person's decision, asked in their client.
	elicit   func(ctx context.Context, req *mcp.CallToolRequest, v any) any
	selected map[string]bool
	reading  map[string]bool // the tools that change nothing
	inputs   map[string]inputInfo
	accounts []string // those a call may name
}

// failed is a tool's problem. When an account is not connected, the agent
// hears which ones it can use; it chooses, since a send begun on one account
// must not be made again on another.
func (s *toolbox) failed(err error) (*mcp.CallToolResult, any, error) {
	res, v, e := failed(err)
	if text, ok := res.Content[0].(*mcp.TextContent); ok && len(s.accounts) > 1 && errors.Is(err, engine.ErrNotAuthorized) {
		text.Text += "; the accounts of this token are " + strings.Join(s.accounts, ", ")
	}
	return res, v, e
}

type inputInfo struct{ account, key bool }

func note[In any](s *toolbox, name string) bool {
	if s.selected != nil && !s.selected[name] {
		return false
	}
	var info inputInfo
	for _, f := range reflect.VisibleFields(reflect.TypeFor[In]()) {
		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if tag == "account" {
			info.account = true
		}
		if tag == "idempotency_key" {
			info.key = true
		}
	}
	s.inputs[name] = info
	return true
}

func known(tool string) bool { return catalog[tool] }

// narrowed is a grant kept to one of its accounts, when the address names
// one.
func narrowed(g policy.Grant, account string) (policy.Grant, error) {
	if account == "" {
		return g, nil
	}
	if !slices.Contains(g.Accounts, account) {
		return g, fmt.Errorf("account: this token has no account called %.40q", account)
	}
	g.Accounts = []string{account}
	return g, nil
}

// brief binds single-account calls and publishes their compact schemas.
func brief(g policy.Grant, inputs map[string]inputInfo) mcp.Middleware {
	first := ""
	if len(g.Accounts) == 1 {
		first = g.Accounts[0]
	}
	var once sync.Once
	var schemas map[string]any // by tool; a server's tools do not change
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if call, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok {
				info := inputs[call.Name]
				if info.key {
					var args struct {
						Key string `json:"idempotency_key"`
					}
					if json.Unmarshal(call.Arguments, &args) == nil && strings.TrimSpace(args.Key) == "" {
						result, _, _ := failed(&app.InputError{Field: "idempotency_key", Problem: "is required"})
						return result, nil
					}
				}
				switch {
				case info.account && first != "":
					call.Arguments = withAccount(call.Arguments, first)
				case !info.account:
					// Agents pass account out of habit; a tool that names no
					// account would refuse the call for it.
					call.Arguments = withoutAccount(call.Arguments)
				}
			}
			res, err := next(ctx, method, req)
			list, ok := res.(*mcp.ListToolsResult)
			if err != nil || !ok {
				return res, err
			}
			once.Do(func() {
				schemas = map[string]any{}
				for _, t := range list.Tools {
					schemas[t.Name] = shorten(t.InputSchema, g.Accounts)
				}
			})
			out := *list
			out.Tools = make([]*mcp.Tool, len(list.Tools))
			for i, t := range list.Tools {
				short := *t
				short.InputSchema = schemas[t.Name]
				out.Tools[i] = &short
			}
			return &out, nil
		}
	}
}

// withAccount fills in the account when a call names none.
func withAccount(args json.RawMessage, account string) json.RawMessage {
	fields := map[string]json.RawMessage{}
	if len(args) > 0 && json.Unmarshal(args, &fields) != nil {
		return args // the tool says what is wrong with it
	}
	if _, named := fields["account"]; named || fields == nil {
		return args
	}
	fields["account"], _ = json.Marshal(account)
	out, err := json.Marshal(fields)
	if err != nil {
		return args
	}
	return out
}

// shorten leaves out of a schema what does not help to fill it in.
func shorten(schema any, accounts []string) any {
	raw, err := json.Marshal(schema)
	if err != nil {
		return schema
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return schema
	}
	if props, ok := m["properties"].(map[string]any); ok && props["account"] != nil {
		if len(accounts) > 1 {
			props["account"] = map[string]any{"type": "string", "enum": accounts, "description": "required account"}
		} else {
			delete(props, "account")
		}
		if req, ok := m["required"].([]any); ok && len(accounts) == 1 {
			if req = slices.DeleteFunc(req, func(v any) bool { return v == "account" }); len(req) > 0 {
				m["required"] = req
			} else {
				delete(m, "required")
			}
		}
	}
	plain(m)
	return m
}

// plain drops "nothing else is allowed" and "or null" at every level.
func plain(v any) {
	switch v := v.(type) {
	case map[string]any:
		if v["additionalProperties"] == false {
			delete(v, "additionalProperties")
		}
		if types, ok := v["type"].([]any); ok && len(types) == 2 && types[0] == "null" {
			v["type"] = types[1]
		}
		for _, child := range v {
			plain(child)
		}
	case []any:
		for _, child := range v {
			plain(child)
		}
	}
}

// withoutAccount drops an account argument the tool does not take.
func withoutAccount(args json.RawMessage) json.RawMessage {
	fields := map[string]json.RawMessage{}
	if len(args) == 0 || json.Unmarshal(args, &fields) != nil {
		return args
	}
	if _, named := fields["account"]; !named {
		return args
	}
	delete(fields, "account")
	out, err := json.Marshal(fields)
	if err != nil {
		return args
	}
	return out
}

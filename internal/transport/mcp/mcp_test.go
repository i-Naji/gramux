package mcpapi_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

var ctx = context.Background()

func connect(t testing.TB, w *World, token string) *mcp.ClientSession {
	t.Helper()
	return connectQuery(t, w, token, "?tools=all")
}
func connectQuery(t testing.TB, w *World, token, query string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	s, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: w.Server.URL + "/mcp" + query, HTTPClient: Client(token), DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func call(t testing.TB, s *mcp.ClientSession, name string, args any) (map[string]any, *mcp.CallToolResult) {
	t.Helper()
	if fields, ok := args.(map[string]any); ok {
		switch name {
		case "send", "file_send", "message_forward", "poll_send", "album_send", "table_send", "location_send", "contact_send", "dice_send":
			if _, ok := fields["idempotency_key"]; !ok {
				fields["idempotency_key"] = rand.Text()
			}
		}
	}
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var out map[string]any
	if raw, err := json.Marshal(res.StructuredContent); err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out, res
}

func text(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func TestTheToolListFollowsTheCallersScopes(t *testing.T) {
	w := New(t)
	list, err := connect(t, w, OwnerToken).ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
		if tool.Description == "" {
			t.Errorf("%s has no description", tool.Name)
		}
	}
	sort.Strings(names)
	// The owner's token has every scope but interact.
	if want := "access album_send chat_export chat_info chat_mark chat_organize chats common_chats contact_send contacts_list dice_send download draft_clear draft_save drafts_list file_send find format_preview inbox link_preview location_send message_context message_delete message_edit message_forward message_pin message_react message_reactions message_readers messages_translate pinned_list poll_close poll_send poll_vote poll_voters profile_photo_save profile_photos read saved_chats saved_read scheduled_change scheduled_list search search_global send show_typing table_send thread_read topics_list unpin_all unseen_list username_resolve view voice_transcribe wait wait_all"; strings.Join(names, " ") != want {
		t.Errorf("tools = %v, want %s", names, want)
	}
	if got := strings.Join(toolNames(t, w, AgentToken), " "); got != "access" {
		t.Errorf("tools of a caller without the scope: %s", got)
	}
}

func toolNames(t testing.TB, w *World, token string) []string {
	t.Helper()
	list, err := connect(t, w, token).ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	return names
}

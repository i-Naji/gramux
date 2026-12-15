package mcpapi_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"testing"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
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
		case "send", "file_send", "bot_start", "bot_send", "bot_press", "inline_send", "research_start", "message_forward", "poll_send", "album_send", "table_send", "location_send", "contact_send", "dice_send":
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
	if want := "access album_send audit catch_up changes channel_join chat_export chat_info chat_mark chat_organize chats common_chats contact_send contacts_list dice_send download draft_clear draft_save drafts_list file_send find format_preview inbox link_preview location_send message_context message_delete message_edit message_forward message_pin message_react message_reactions message_readers messages_translate pending_replies pinned_list poll_close poll_send poll_vote poll_voters posts_search profile_photo_save profile_photos read research_cancel research_result research_start research_status saved_chats saved_read scheduled_change scheduled_list search search_global send show_typing table_send thread_read topics_list unpin_all unseen_list usage username_resolve view voice_transcribe wait wait_all"; strings.Join(names, " ") != want {
		t.Errorf("tools = %v, want %s", names, want)
	}
	for token, want := range map[string]string{
		AgentToken:  "access audit research_cancel research_result research_start research_status",
		TalkerToken: "access audit bot_press bot_read bot_send bot_start",
	} {
		if got := strings.Join(toolNames(t, w, token), " "); got != want {
			t.Errorf("tools of %s: %s, want %s", token, got, want)
		}
	}
	if got := toolNames(t, w, ChatsToken); slices.Contains(got, "contacts_list") || !slices.Contains(got, "find") {
		t.Errorf("tools of a caller with the chats scope only: %v", got)
	}
}

func TestAJobBelongsToTheCallerWhoStartedIt(t *testing.T) {
	w := New(t)
	s := connect(t, w, OwnerToken)
	started, res := call(t, s, "research_start", w.Request())
	id, _ := started["id"].(string)
	if res.IsError || id == "" || started["state"] != "queued" {
		t.Fatalf("start: %v %s", started, text(res))
	}
	w.Drain()
	status, _ := call(t, s, "research_status", map[string]any{"job_id": id})
	if status["state"] != "done" || status["research_status"] != "partial" {
		t.Fatalf("status: %v", status)
	}
	result, res := call(t, s, "research_result", map[string]any{"job_id": id})
	found, _ := result["findings"].([]any)
	if res.IsError || len(found) != 5 {
		t.Fatalf("result: %v %s", result, text(res))
	}
	if n := len(w.Engine.Delivered()); n != 1 {
		t.Errorf("deliveries = %d, want 1", n)
	}

	other := connect(t, w, OtherToken)
	for _, tool := range []string{"research_status", "research_result", "research_cancel"} {
		if _, res := call(t, other, tool, map[string]any{"job_id": id}); !res.IsError || !strings.Contains(text(res), "not_found") {
			t.Errorf("T2 %s on T1's job: error=%v %s", tool, res.IsError, text(res))
		}
	}
	if _, res := call(t, other, "research_start", w.Request()); !res.IsError || !strings.Contains(text(res), "forbidden") {
		t.Errorf("T2 start on T1's account: error=%v %s", res.IsError, text(res))
	}

	// The research-only agent cannot join or deliver, and reads no text.
	agent := connect(t, w, AgentToken)
	if _, res := call(t, agent, "research_start", w.Request()); !res.IsError {
		t.Errorf("an agent without the join scope started a joining job")
	}
	result, res = call(t, agent, "research_result", map[string]any{"job_id": id})
	if res.IsError || strings.Contains(text(res), "Aria 2.1") {
		t.Errorf("result for the agent: error=%v %s", res.IsError, text(res))
	}
	if found, _ = result["findings"].([]any); len(found) != 5 {
		t.Errorf("the agent sees %d findings, want the 5 links", len(found))
	}
}

func TestABadToolCallIsAToolErrorThatNamesTheField(t *testing.T) {
	w := New(t)
	s := connect(t, w, OwnerToken)
	bad := w.Request()
	bad["sources"] = []string{"A"}
	if _, res := call(t, s, "research_start", bad); !res.IsError || !strings.Contains(text(res), "sources") {
		t.Errorf("bad source: error=%v %s", res.IsError, text(res))
	}
	if _, res := call(t, s, "research_result", map[string]any{"job_id": "nope"}); !res.IsError {
		t.Errorf("unknown job: %s", text(res))
	}
}

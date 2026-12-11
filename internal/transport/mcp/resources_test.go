package mcpapi_test

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func TestResourcesAndPromptsFollowTheGrant(t *testing.T) {
	w := New(t)
	s := connect(t, w, OwnerToken)
	list, err := s.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var uris []string
	for _, r := range list.Resources {
		uris = append(uris, r.URI)
	}
	if got := strings.Join(uris, " "); !strings.Contains(got, "telegram://access") || !strings.Contains(got, "telegram://U1/chats") {
		t.Errorf("resources: %s", got)
	}
	for _, uri := range []string{"telegram://access", "telegram://U1/chats", "telegram://U1/chat/user:501/recent"} {
		res, err := s.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		if err != nil || len(res.Contents) != 1 || res.Contents[0].Text == "" {
			t.Errorf("%s: %v", uri, err)
		}
	}
	// A chat outside the read list is refused like the read tool refuses it.
	if _, err := s.ReadResource(ctx, &mcp.ReadResourceParams{URI: "telegram://U1/chat/user:999/recent"}); err == nil {
		t.Error("an unreadable chat was read")
	}
	prompts, err := s.ListPrompts(ctx, nil)
	if err != nil || len(prompts.Prompts) < 2 {
		t.Fatalf("prompts: %+v %v", prompts, err)
	}
	got, err := s.GetPrompt(ctx, &mcp.GetPromptParams{Name: "digest", Arguments: map[string]string{"chat": "user:501", "since": "7d"}})
	if err != nil || !strings.Contains(got.Messages[0].Content.(*mcp.TextContent).Text, "user:501 since 7d") {
		t.Errorf("digest prompt: %+v %v", got, err)
	}
}

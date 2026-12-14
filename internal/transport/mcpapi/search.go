package mcpapi

import (
	"context"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type chatSearchArgs struct {
	Cursor   string `json:"cursor,omitempty"`
	Account  string `json:"account" jsonschema:"the Telegram account"`
	Chat     string `json:"chat,omitempty" jsonschema:"id, such as user:123"`
	Text     string `json:"q,omitempty" jsonschema:"words to find"`
	BeforeID int    `json:"before_id,omitempty" jsonschema:"pass next_before_id for more"`
	Limit    int    `json:"limit,omitempty" jsonschema:"default 20, at most 100"`
	searchFilterArgs
	windowArgs
	outputArgs
}

// searchFilterArgs keep a search to one person or one kind of message.
type searchFilterArgs struct {
	From       string `json:"from,omitempty" jsonschema:"one person's only"`
	Media      string `json:"media,omitempty" jsonschema:"photo|video|voice|round|file|link|music|gif"`
	MentionsMe bool   `json:"mentions_me,omitempty"`
	Pinned     bool   `json:"pinned,omitempty"`
}

type waitArgs struct {
	Account     string `json:"account" jsonschema:"the Telegram account"`
	Chat        string `json:"chat,omitempty" jsonschema:"id, such as user:123"`
	AfterID     int    `json:"after_id,omitempty" jsonschema:"pass newest_id of the last wait; without it, from now"`
	WaitSeconds int    `json:"wait_seconds,omitempty" jsonschema:"default 30, at most 50"`
	outputArgs
}

type globalSearchArgs struct {
	Account string `json:"account" jsonschema:"the Telegram account"`
	Text    string `json:"q" jsonschema:"words to find"`
	Kind    string `json:"kind,omitempty" jsonschema:"user, group or channel"`
	Cursor  string `json:"cursor,omitempty" jsonschema:"next of the page before"`
	Limit   int    `json:"limit,omitempty" jsonschema:"default 20, at most 100"`
	windowArgs
	outputArgs
}

// searchTools offers searches on Telegram's servers to a caller with the
// read scope.
func searchTools(s *toolbox, svc *app.Service, g policy.Grant) {
	tool(s, &mcp.Tool{
		Name:        "search",
		Title:       "Search a chat",
		Description: "Search one chat, or all without chat. q is optional with a filter; from, mentions_me, pinned need chat." + others,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: yes()},
	}, func(ctx context.Context, in chatSearchArgs) (any, error) {
		since, until, err := in.window(svc)
		if err != nil {
			return nil, err
		}
		if in.Chat == "" {
			if in.From != "" || in.MentionsMe || in.Pinned {
				return nil, &app.InputError{Field: "chat", Problem: "is needed for from, mentions_me and pinned"}
			}
			return svc.SearchAll(ctx, g, in.Account, app.GlobalSearch{Text: in.Text, Media: in.Media, Cursor: in.Cursor, Limit: in.Limit, Since: since, Until: until})
		}
		return svc.ChatSearch(ctx, g, in.Account, in.Chat, app.SearchQuery{Text: in.Text, BeforeID: in.BeforeID, Limit: in.Limit, Since: since, Until: until,
			From: in.From, Media: in.Media, MentionsMe: in.MentionsMe, Pinned: in.Pinned})
	})
	tool(s, &mcp.Tool{
		Name:  "search_global",
		Title: "Search all chats",
		Description: "Finds messages by words in all chats of the read list, newest first. A page can be short, or empty, and " +
			"still have next." + others,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: yes()},
	}, func(ctx context.Context, in globalSearchArgs) (any, error) {
		since, until, err := in.window(svc)
		if err != nil {
			return nil, err
		}
		return svc.SearchAll(ctx, g, in.Account, app.GlobalSearch{Text: in.Text, Kind: in.Kind, Cursor: in.Cursor, Limit: in.Limit, Since: since, Until: until})
	})
}

func waitTool(s *toolbox, svc *app.Service, g policy.Grant) {
	tool(s, &mcp.Tool{
		Name:        "wait",
		Title:       "Wait for a new message",
		Description: "Waits for a message newer than after_id and returns it, or timed_out." + others,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: yes()},
	}, func(ctx context.Context, in waitArgs) (any, error) {
		return svc.ChatWait(ctx, g, in.Account, in.Chat, app.WaitQuery{AfterID: in.AfterID, WaitSeconds: in.WaitSeconds})
	})
}

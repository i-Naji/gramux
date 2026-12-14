package mcpapi

import (
	"context"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type editArgs struct {
	Account   string        `json:"account" jsonschema:"the Telegram account"`
	Chat      string        `json:"chat" jsonschema:"id, such as user:123"`
	MessageID int           `json:"message_id"`
	Text      string        `json:"text"`
	Buttons   [][]buttonArg `json:"buttons,omitempty" jsonschema:"bots: give again to keep them"`
	Format    string        `json:"format,omitempty" jsonschema:"markdown or html"`
}

type deleteArgs struct {
	Account    string `json:"account" jsonschema:"the Telegram account"`
	Chat       string `json:"chat" jsonschema:"id, such as user:123"`
	MessageIDs []int  `json:"message_ids" jsonschema:"1 to 20"`
}

type forwardArgs struct {
	Account        string `json:"account" jsonschema:"the Telegram account"`
	Chat           string `json:"chat" jsonschema:"the chat to forward to"`
	From           string `json:"from" jsonschema:"the chat they are in"`
	MessageIDs     []int  `json:"message_ids" jsonschema:"1 to 20, in order"`
	Copy           bool   `json:"copy,omitempty" jsonschema:"send as new messages, without forwarded from"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"the same key again does not act twice"`
}

type reactArgs struct {
	Account   string `json:"account" jsonschema:"the Telegram account"`
	Chat      string `json:"chat" jsonschema:"id, such as user:123"`
	MessageID int    `json:"message_id"`
	Emoji     string `json:"emoji,omitempty" jsonschema:"such as 👍; empty takes it away"`
}

// messageTools offers changes to messages to a caller with the send scope;
// deleting needs the delete scope as well.
func messageTools(s *toolbox, svc *app.Service, g policy.Grant) {
	tool(s, &mcp.Tool{
		Name:        "message_edit",
		Title:       "Edit a message",
		Description: "Replaces the text of the person's own message. Only what they asked to change.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: no(), OpenWorldHint: yes()},
	}, func(ctx context.Context, in editArgs) (any, error) {
		return svc.ChatEdit(ctx, g, in.Account, in.Chat, in.MessageID, app.EditRequest{Text: in.Text, Buttons: buttonsOf(in.Buttons), Format: in.Format})
	})
	tool(s, &mcp.Tool{
		Name:        "message_react",
		Title:       "React to a message",
		Description: "Sets the person's reaction, or takes it away. Everyone in the chat sees it.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: no(), OpenWorldHint: yes()},
	}, func(ctx context.Context, in reactArgs) (any, error) {
		return svc.ChatReact(ctx, g, in.Account, in.Chat, in.MessageID, app.ReactRequest{Emoji: in.Emoji})
	})
	if g.Can(policy.ScopeRead) {
		tool(s, &mcp.Tool{
			Name:        "message_forward",
			Title:       "Forward messages",
			Description: "Forwards messages from a chat of the read list to one of the send list, showing their origin." + asked,
			Annotations: &mcp.ToolAnnotations{DestructiveHint: no(), OpenWorldHint: yes()},
		}, func(ctx context.Context, in forwardArgs) (any, error) {
			return svc.ChatForward(ctx, g, in.Account, in.Chat, app.ForwardRequest{From: in.From, IDs: in.MessageIDs, Copy: in.Copy, IdempotencyKey: in.IdempotencyKey})
		})
	}
	if g.Can(policy.ScopeDelete) {
		tool(s, &mcp.Tool{
			Name:        "message_delete",
			Title:       "Delete the account's messages",
			Description: "Deletes the person's own messages for everyone, for good. Only what they asked to delete, by id.",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: yes(), IdempotentHint: true, OpenWorldHint: yes()},
		}, func(ctx context.Context, in deleteArgs) (any, error) {
			return svc.ChatDelete(ctx, g, in.Account, in.Chat, app.DeleteRequest{IDs: in.MessageIDs})
		})
	}
}

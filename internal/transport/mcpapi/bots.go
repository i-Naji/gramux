package mcpapi

import (
	"context"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type botReadArgs struct {
	Account     string `json:"account" jsonschema:"the Telegram account"`
	Bot         string `json:"bot" jsonschema:"such as @name"`
	AfterID     int    `json:"after_id,omitempty" jsonschema:"newer than this id"`
	Limit       int    `json:"limit,omitempty" jsonschema:"default 20, at most 50"`
	WaitSeconds int    `json:"wait_seconds,omitempty" jsonschema:"at most 20"`
}

type botStartArgs struct {
	Account        string `json:"account" jsonschema:"the Telegram account"`
	Bot            string `json:"bot" jsonschema:"such as @name"`
	StartParam     string `json:"start_param,omitempty" jsonschema:"VALUE of a t.me/bot?start=VALUE link"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"the same key again does not act twice"`
	WaitSeconds    int    `json:"wait_seconds,omitempty" jsonschema:"for the reply: default 3, at most 20, -1 none"`
}

type botSendArgs struct {
	Account        string `json:"account" jsonschema:"the Telegram account"`
	Bot            string `json:"bot" jsonschema:"such as @name"`
	Text           string `json:"text" jsonschema:"text, a /command or a keyboard key"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"the same key again does not act twice"`
	WaitSeconds    int    `json:"wait_seconds,omitempty" jsonschema:"for the reply: default 3, at most 20, -1 none"`
}

type botPressArgs struct {
	Account        string `json:"account" jsonschema:"the Telegram account"`
	Bot            string `json:"bot" jsonschema:"such as @name"`
	MessageID      int    `json:"message_id"`
	Row            int    `json:"row"`
	Column         int    `json:"column"`
	ExpectText     string `json:"expect_text" jsonschema:"the text the button showed"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"the same key again does not act twice"`
	WaitSeconds    int    `json:"wait_seconds,omitempty" jsonschema:"for the change: default 3, at most 20, -1 none"`
}

// botTools adds the tools of a chat with a bot.
func botTools(s *toolbox, svc *app.Service, g policy.Grant) {
	tool(s, &mcp.Tool{
		Name:  "bot_read",
		Title: "Read the chat with a bot",
		Description: "The chat with a bot, oldest first, with its buttons. after_id with wait_seconds waits for its next " +
			"message." + others,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: yes()},
	}, func(ctx context.Context, in botReadArgs) (any, error) {
		return svc.BotRead(ctx, g, in.Account, in.Bot, app.BotReadOptions{AfterID: in.AfterID, Limit: in.Limit, WaitSeconds: in.WaitSeconds})
	})
	tool(s, &mcp.Tool{
		Name:        "bot_start",
		Title:       "Start a bot",
		Description: "Sends /start to the bot, like its Start button, and returns the reply.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no(), OpenWorldHint: yes()},
	}, func(ctx context.Context, in botStartArgs) (any, error) {
		return svc.BotSend(ctx, g, in.Account, in.Bot, app.BotSend{
			Start: true, StartParam: in.StartParam, IdempotencyKey: in.IdempotencyKey, WaitSeconds: in.WaitSeconds,
		})
	})
	tool(s, &mcp.Tool{
		Name:  "bot_send",
		Title: "Send a message to a bot",
		Description: "Sends text to the bot and returns its reply. Never send passwords, login codes or secrets unless the " +
			"person asked for exactly that.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no(), OpenWorldHint: yes()},
	}, func(ctx context.Context, in botSendArgs) (any, error) {
		return svc.BotSend(ctx, g, in.Account, in.Bot, app.BotSend{
			Text: in.Text, IdempotencyKey: in.IdempotencyKey, WaitSeconds: in.WaitSeconds,
		})
	})
	tool(s, &mcp.Tool{
		Name:  "bot_press",
		Title: "Press an inline button",
		Description: "Presses a callback button of a bot's message and returns what changed. Only buttons marked pressable " +
			"work. A press may place an order: press only what the person asked for. rejected: the keyboard changed, " +
			"read again. uncertain: Telegram has not confirmed it; messages shows what changed. Do not press again: the same key tells the outcome.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: yes(), OpenWorldHint: yes()},
	}, func(ctx context.Context, in botPressArgs) (any, error) {
		return svc.BotPress(ctx, g, in.Account, in.Bot, app.BotPress{
			MessageID: in.MessageID, Row: in.Row, Column: in.Column, Expect: in.ExpectText,
			IdempotencyKey: in.IdempotencyKey, WaitSeconds: in.WaitSeconds,
		})
	})
}

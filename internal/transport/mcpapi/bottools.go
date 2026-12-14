package mcpapi

import (
	"context"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// buttonArg is one inline button under a bot's message.
type buttonArg struct {
	Text string `json:"text"`
	Data string `json:"data,omitempty" jsonschema:"comes back in presses"`
	URL  string `json:"url,omitempty"`
}

func buttonsOf(rows [][]buttonArg) [][]engine.OutButton {
	if rows == nil {
		return nil
	}
	out := make([][]engine.OutButton, len(rows))
	for i, row := range rows {
		out[i] = make([]engine.OutButton, len(row))
		for j, b := range row {
			out[i][j] = engine.OutButton{Text: b.Text, Data: b.Data, URL: b.URL}
		}
	}
	return out
}

type pressesArgs struct {
	Account     string `json:"account" jsonschema:"the bot account"`
	Chat        string `json:"chat" jsonschema:"id, such as user:123, or me"`
	After       int    `json:"after,omitempty" jsonschema:"next of the last call"`
	WaitSeconds int    `json:"wait_seconds,omitempty" jsonschema:"wait this long for a press, at most 50"`
}

type commandsArgs struct {
	Account  string              `json:"account" jsonschema:"the bot account"`
	Commands []engine.BotCommand `json:"commands" jsonschema:"the whole menu, such as [{command: digest, description: ...}]; empty clears it"`
}

// hasBot reports whether any of the grant's accounts is a bot.
func hasBot(svc *app.Service, g policy.Grant) bool {
	for _, id := range g.Accounts {
		if svc.Bots[engine.Account{Tenant: g.Tenant, User: id}] {
			return true
		}
	}
	return false
}

// allBots reports whether every account of the grant is a bot.
func allBots(svc *app.Service, g policy.Grant) bool {
	for _, id := range g.Accounts {
		if !svc.Bots[engine.Account{Tenant: g.Tenant, User: id}] {
			return false
		}
	}
	return len(g.Accounts) > 0
}

// botOnly are the tools a token of bot accounts alone is offered.
var botOnly = map[string]bool{
	"access": true, "audit": true, "chats": true, "read": true, "wait": true, "send": true,
	"message_edit": true, "message_delete": true, "message_react": true, "presses": true, "commands_set": true,
	"format_preview": true, "approval_status": true, "notify_owner": true, "ask_owner": true, "cancel_ask": true, "owner_wait": true,
	"owner_status": true, "usage": true, "file_send": true, "poll_send": true, "bot_events": true, "inline_answer": true, "join_decide": true,
}

// botTools adds the tools only a bot account has.
func botAccountTools(s *toolbox, svc *app.Service, g policy.Grant) {
	if !hasBot(svc, g) {
		return
	}
	if g.Can(policy.ScopeRead) {
		tool(s, &mcp.Tool{
			Name:  "bot_events",
			Title: "The bot's inline queries and group changes",
			Description: "Inline queries to the bot from people allowed to drive it (answer with inline_answer within about 15 seconds), " +
				"and people joining, leaving or asking to join its groups. Pass next as after to wait for more.",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: yes()},
		}, func(ctx context.Context, in botEventsArgs) (any, error) {
			return svc.BotEvents(ctx, g, in.Account, in.After, in.WaitSeconds)
		})
		tool(s, &mcp.Tool{
			Name:  "presses",
			Title: "Presses of the bot's buttons",
			Description: "Who pressed which of the bot's inline buttons in a chat, oldest first, with the button's data. " +
				"Each press was answered at once: reply by sending or editing a message. Pass next as after to wait for more.",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: yes()},
		}, func(ctx context.Context, in pressesArgs) (any, error) {
			return svc.BotPresses(ctx, g, in.Account, in.Chat, in.After, in.WaitSeconds)
		})
	}
	if g.Can(policy.ScopeSend) {
		tool(s, &mcp.Tool{
			Name:        "commands_set",
			Title:       "Set the bot's command menu",
			Description: "Replaces the bot's command menu, which everyone writing to it sees. Commands arrive as messages, such as /digest.",
			Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: no(), OpenWorldHint: yes()},
		}, func(ctx context.Context, in commandsArgs) (any, error) {
			return svc.BotCommandsSet(ctx, g, in.Account, in.Commands)
		})
	}
}

type previewArgs struct {
	Text   string `json:"text"`
	Format string `json:"format,omitempty" jsonschema:"markdown or html"`
}

// previewTool shows what a formatted text becomes, without sending it.
func previewTool(s *toolbox, svc *app.Service, g policy.Grant) {
	if !g.Can(policy.ScopeSend) {
		return
	}
	tool(s, &mcp.Tool{
		Name:        "format_preview",
		Title:       "Preview a formatted message",
		Description: "The parts and formatting send would make of a text. Sends nothing.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no()},
	}, func(ctx context.Context, in previewArgs) (any, error) {
		parts, err := svc.FormatPreview(in.Text, in.Format)
		if err != nil {
			return nil, err
		}
		return map[string]any{"parts": parts}, nil
	})
}

type approvalArgs struct {
	Account     string `json:"account,omitempty" jsonschema:"ignored: an approval names its account"`
	ApprovalID  string `json:"approval_id"`
	WaitSeconds int    `json:"wait_seconds,omitempty" jsonschema:"wait this long for the decision, at most 50"`
}

// approvalTool lets a caller whose writes wait for approval learn the outcome.
func approvalTool(s *toolbox, svc *app.Service, g policy.Grant) {
	if len(g.Approve) == 0 {
		return
	}
	tool(s, &mcp.Tool{
		Name:  "approval_status",
		Title: "Where an approval stands",
		Description: "A write of this token waiting for the owner's approval: pending, approved, carrying_out, done (with its result), " +
			"partly_sent, uncertain, failed, denied or expired. Approved writes are carried out as asked; never send the same thing again yourself.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no()},
	}, func(ctx context.Context, in approvalArgs) (any, error) {
		return svc.ApprovalStatus(ctx, g, in.ApprovalID, in.WaitSeconds)
	})
}

type notifyArgs struct {
	Text           string `json:"text"`
	Format         string `json:"format,omitempty" jsonschema:"markdown or html"`
	IdempotencyKey string `json:"idempotency_key"`
}

type cancelAskArgs struct {
	IdempotencyKey string `json:"idempotency_key"`
}
type askArgs struct {
	ExpiresSeconds int      `json:"expires_seconds,omitempty" jsonschema:"lifetime in seconds, default and maximum 3600"`
	ButtonsOnly    bool     `json:"buttons_only,omitempty" jsonschema:"ignore typed replies"`
	Question       string   `json:"question"`
	Options        []string `json:"options,omitempty" jsonschema:"up to 8 choices, shown as buttons"`
	Format         string   `json:"format,omitempty" jsonschema:"markdown or html"`
	IdempotencyKey string   `json:"idempotency_key" jsonschema:"ask again with the same key to keep waiting"`
	WaitSeconds    int      `json:"wait_seconds,omitempty" jsonschema:"wait this long for the answer, at most 50"`
}

type ownerWaitArgs struct {
	AfterID     int `json:"after_id,omitempty" jsonschema:"newest_id of the last call"`
	AfterPress  int `json:"after_press,omitempty" jsonschema:"next_press of the last call"`
	WaitSeconds int `json:"wait_seconds,omitempty" jsonschema:"at most 50"`
}

// ownerTools reach the owner through the owner bot.
func ownerTools(s *toolbox, svc *app.Service, g policy.Grant) {
	if !g.Can(policy.ScopeAsk) {
		return
	}
	tool(s, &mcp.Tool{Name: "cancel_ask", Title: "Cancel a question", Description: "Close your own open ask_owner question by its idempotency_key."}, func(ctx context.Context, in cancelAskArgs) (any, error) {
		return struct{}{}, svc.CancelAsk(ctx, g, in.IdempotencyKey)
	})
	tool(s, &mcp.Tool{
		Name:  "ask_owner",
		Title: "Ask the owner",
		Description: "Asks the owner through their bot, with optional choices as buttons, and waits for a press or a typed " +
			"reply. Reply directly to the card when several questions are open. Repeat a waiting call with the same idempotency_key. Expired and cancelled questions are final. An uncertain question may not have arrived.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no(), OpenWorldHint: yes()},
	}, func(ctx context.Context, in askArgs) (any, error) {
		return svc.AskOwner(ctx, g, app.Ask{Question: in.Question, Options: in.Options, Format: in.Format,
			IdempotencyKey: in.IdempotencyKey, WaitSeconds: in.WaitSeconds, ExpiresSeconds: in.ExpiresSeconds, ButtonsOnly: in.ButtonsOnly})
	})
	if !g.Can(policy.ScopeOwner) {
		return
	}
	tool(s, &mcp.Tool{
		Name:        "notify_owner",
		Title:       "Message the owner",
		Description: "Sends the owner a message through their bot, such as a result or an alert.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no(), OpenWorldHint: yes()},
	}, func(ctx context.Context, in notifyArgs) (any, error) {
		return svc.NotifyOwner(ctx, g, app.OwnerMessage{Text: in.Text, Format: in.Format, IdempotencyKey: in.IdempotencyKey})
	})
	tool(s, &mcp.Tool{
		Name:        "owner_status",
		Title:       "Live status for the owner",
		Description: "Keeps one message per key in the owner's bot chat and edits it on each call: thinking, working, done with a summary.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no(), OpenWorldHint: yes()},
	}, func(ctx context.Context, in statusArgs) (any, error) {
		return svc.OwnerStatus(ctx, g, app.StatusRequest{Key: in.Key, Text: in.Text, Format: in.Format})
	})
	tool(s, &mcp.Tool{
		Name:  "owner_wait",
		Title: "Wait for the owner",
		Description: "The owner's own messages to their bot (instructions, /commands) and button presses since the cursors, " +
			"waiting for one. Only the paired owner's come through.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: yes()},
	}, func(ctx context.Context, in ownerWaitArgs) (any, error) {
		return svc.OwnerWait(ctx, g, in.AfterID, in.AfterPress, in.WaitSeconds)
	})
}

type usageArgs struct {
	Account string `json:"account,omitempty"`
}

// usageTool says where the caps on the caller's writes stand.
func usageTool(s *toolbox, svc *app.Service, g policy.Grant) {
	if !g.Can(policy.ScopeSend) && !g.Can(policy.ScopeDelete) && !g.Can(policy.ScopeOwner) {
		return
	}
	tool(s, &mcp.Tool{
		Name:        "usage",
		Title:       "Caps on writes",
		Description: "Where the owner's caps on this token's writes stand: messages per hour and day, new people per day, deletions per day, used and left.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no()},
	}, func(ctx context.Context, in usageArgs) (any, error) {
		return svc.Usage(ctx, g, in.Account)
	})
}

type statusArgs struct {
	Key    string `json:"key" jsonschema:"names the status message; the same key edits it"`
	Text   string `json:"text"`
	Format string `json:"format,omitempty" jsonschema:"markdown or html"`
}

type botEventsArgs struct {
	Account     string `json:"account,omitempty"`
	After       int    `json:"after,omitempty"`
	WaitSeconds int    `json:"wait_seconds,omitempty" jsonschema:"at most 50"`
}

type inlineAnswerArgs struct {
	Account      string                 `json:"account,omitempty"`
	QueryID      string                 `json:"query_id"`
	Results      []engine.InlineArticle `json:"results" jsonschema:"1 to 20: title, description, and the text sent when chosen"`
	CacheSeconds int                    `json:"cache_seconds,omitempty"`
}

type joinDecideArgs struct {
	Account string `json:"account,omitempty"`
	Chat    string `json:"chat"`
	User    string `json:"user"`
	Approve bool   `json:"approve"`
}

// botAnswerTools answer what bot_events brings.
func botAnswerTools(s *toolbox, svc *app.Service, g policy.Grant) {
	if !hasBot(svc, g) || !g.Can(policy.ScopeSend) {
		return
	}
	tool(s, &mcp.Tool{Name: "inline_answer", Title: "Answer an inline query",
		Description: "Answers an inline_query event of the bot's with articles; the person picks one and its text is sent.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no(), OpenWorldHint: yes()}},
		func(ctx context.Context, in inlineAnswerArgs) (any, error) {
			return svc.InlineAnswer(ctx, g, in.Account, in.QueryID, in.Results, in.CacheSeconds)
		})
	tool(s, &mcp.Tool{Name: "join_decide", Title: "Approve or decline a join request",
		Description: "Approves or declines a join_request event in a group the bot administers, on the send list.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: no(), OpenWorldHint: yes()}},
		func(ctx context.Context, in joinDecideArgs) (any, error) {
			return svc.JoinDecide(ctx, g, in.Account, in.Chat, in.User, in.Approve)
		})
}

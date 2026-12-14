package mcpapi

import (
	"context"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// toChat is a chat of the send list, as the tools below name it.
type toChat struct {
	Account string `json:"account" jsonschema:"the Telegram account"`
	Chat    string `json:"chat" jsonschema:"id, such as user:123"`
}

// whenArgs lets a send wait.
type whenArgs struct {
	SendAt string `json:"send_at,omitempty" jsonschema:"RFC 3339 time, to send it later"`
}

func (w whenArgs) time() (time.Time, error) { return rfc3339("send_at", w.SendAt) }

func rfc3339(field, text string) (time.Time, error) {
	if text == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return t, &app.InputError{Field: field, Problem: "is an RFC 3339 time such as 2026-12-13T08:00:00+03:30"}
	}
	return t, nil
}

// onceArgs go with every send of the tools below.
type onceArgs struct {
	whenArgs
	ReplyTo        int    `json:"reply_to,omitempty" jsonschema:"message id"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"the same key again does not act twice"`
}

type locationArgs struct {
	toChat
	Lat     float64 `json:"lat"`
	Long    float64 `json:"long"`
	Title   string  `json:"title,omitempty" jsonschema:"to show it as a venue"`
	Address string  `json:"address,omitempty"`
	onceArgs
}

type contactArgs struct {
	toChat
	Phone     string `json:"phone"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name,omitempty"`
	onceArgs
}

type diceArgs struct {
	toChat
	Emoji string `json:"emoji" jsonschema:"one of 🎲 🎯 🏀 ⚽ 🎳 🎰"`
	onceArgs
}

type tableArg struct {
	Title   string     `json:"title,omitempty"`
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows" jsonschema:"one cell for each column; https:// cells become links"`
}

type tablesArgs struct {
	toChat
	Tables []tableArg `json:"tables" jsonschema:"at most 480 rows together"`
	onceArgs
}

type scheduledArgs struct {
	toChat
	MessageIDs []int  `json:"message_ids"`
	Do         string `json:"do" jsonschema:"send_now or delete"`
}

type draftArgs struct {
	toChat
	Text    string `json:"text"`
	ReplyTo int    `json:"reply_to,omitempty" jsonschema:"message id"`
	Replace bool   `json:"replace,omitempty" jsonschema:"write over a draft that is there"`
}

type typingArgs struct {
	toChat
	As      string `json:"as,omitempty" jsonschema:"typing, recording_voice or sending_file"`
	Seconds int    `json:"seconds,omitempty" jsonschema:"default 5, at most 45"`
}

type toMessage struct {
	toChat
	MessageID int `json:"message_id"`
}

type votersArgs struct {
	onMessage
	Cursor string `json:"cursor,omitempty" jsonschema:"next of the page before"`
	Limit  int    `json:"limit,omitempty" jsonschema:"at most 50"`
}

type linkArgs struct {
	Account string `json:"account" jsonschema:"the Telegram account"`
	URL     string `json:"url"`
}

type translateArgs struct {
	onChat
	MessageIDs []int  `json:"message_ids" jsonschema:"1 to 20"`
	To         string `json:"to" jsonschema:"such as en"`
}

type inlineArgs struct {
	toChat
	Bot    string `json:"bot" jsonschema:"such as @gif"`
	Query  string `json:"query"`
	Cursor string `json:"cursor,omitempty" jsonschema:"next of the page before"`
}

type inlineSendArgs struct {
	toChat
	Bot      string `json:"bot"`
	Query    string `json:"query"`
	ResultID string `json:"result_id"`
	Title    string `json:"title,omitempty" jsonschema:"its title, as shown"`
	onceArgs
}

// sends is the annotation of a tool that sends something new.
func sends() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{DestructiveHint: no(), OpenWorldHint: yes()}
}

// changes is the annotation of a tool that changes what is there and can be
// called again.
func changes(destroys bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: &destroys, OpenWorldHint: yes()}
}

func sendCard(ctx context.Context, svc *app.Service, g policy.Grant, to toChat, o onceArgs, card engine.Card) (any, error) {
	at, err := o.time()
	if err != nil {
		return nil, err
	}
	return svc.CardSend(ctx, g, to.Account, to.Chat, app.CardRequest{Card: card, ReplyTo: o.ReplyTo, SendAt: at, IdempotencyKey: o.IdempotencyKey})
}

// composeTools offers what is neither text, file nor poll, and what is
// prepared for later.
func composeTools(s *toolbox, svc *app.Service, g policy.Grant) {
	if g.Can(policy.ScopeRead) {
		tool(s, &mcp.Tool{
			Name: "drafts_list", Title: "Unsent drafts",
			Description: "What the person began to write and did not send.",
			Annotations: looks(),
		}, func(ctx context.Context, in accountArgs) (any, error) { return svc.DraftList(ctx, g, in.Account) })
		tool(s, &mcp.Tool{
			Name: "poll_voters", Title: "Who voted in a poll",
			Description: "Who voted for what in a public poll; options count from 0.",
			Annotations: looks(),
		}, func(ctx context.Context, in votersArgs) (any, error) {
			return svc.PollVoters(ctx, g, in.Account, in.Chat, in.MessageID, app.VotersQuery{Cursor: in.Cursor, Limit: in.Limit})
		})
		tool(s, &mcp.Tool{
			Name: "scheduled_list", Title: "Messages waiting to be sent",
			Description: "Messages waiting to be sent; date is when.",
			Annotations: looks(),
		}, func(ctx context.Context, in toChat) (any, error) {
			return svc.ScheduledList(ctx, g, in.Account, in.Chat)
		})
		tool(s, &mcp.Tool{
			Name: "messages_translate", Title: "Translate messages",
			Description: "Messages in another language, by Telegram; denied without Premium." + others,
			Annotations: looks(),
		}, func(ctx context.Context, in translateArgs) (any, error) {
			return svc.Translate(ctx, g, in.Account, in.Chat, app.TranslateRequest{MessageIDs: in.MessageIDs, To: in.To})
		})
	}
	if g.Can(policy.ScopeSend) || g.Can(policy.ScopeDelete) {
		tool(s, &mcp.Tool{
			Name: "scheduled_change", Title: "Send or delete scheduled messages",
			Description: "Sends messages of scheduled_list now (sent_ids are their new ids), " +
				"or deletes them unsent, which needs the delete scope.",
			Annotations: changes(true),
		}, func(ctx context.Context, in scheduledArgs) (any, error) {
			return svc.ScheduledChange(ctx, g, in.Account, in.Chat, app.ScheduledRequest{MessageIDs: in.MessageIDs, Do: in.Do})
		})
	}
	if !g.Can(policy.ScopeSend) {
		return
	}
	tool(s, &mcp.Tool{
		Name: "location_send", Title: "Send a place",
		Description: "Sends a point on the map, or a venue when it has a title." + asked,
		Annotations: sends(),
	}, func(ctx context.Context, in locationArgs) (any, error) {
		return sendCard(ctx, svc, g, in.toChat, in.onceArgs, engine.Card{Place: &engine.Place{Lat: in.Lat, Long: in.Long, Title: in.Title, Address: in.Address}})
	})
	tool(s, &mcp.Tool{
		Name: "contact_send", Title: "Share a contact",
		Description: "Sends a name and phone number. Share a number only when the person gave it for this.",
		Annotations: sends(),
	}, func(ctx context.Context, in contactArgs) (any, error) {
		return sendCard(ctx, svc, g, in.toChat, in.onceArgs, engine.Card{Contact: &engine.Number{Phone: in.Phone, FirstName: in.FirstName, LastName: in.LastName}})
	})
	tool(s, &mcp.Tool{
		Name: "dice_send", Title: "Throw dice",
		Description: "Throws dice, darts or a ball; value is the result." + asked,
		Annotations: sends(),
	}, func(ctx context.Context, in diceArgs) (any, error) {
		return sendCard(ctx, svc, g, in.toChat, in.onceArgs, engine.Card{Dice: in.Emoji})
	})
	tool(s, &mcp.Tool{
		Name: "table_send", Title: "Send a table",
		Description: "Sends tables that Telegram shows as tables. Premium only: when denied, send an image with file_send." + asked,
		Annotations: sends(),
	}, func(ctx context.Context, in tablesArgs) (any, error) {
		at, err := in.time()
		if err != nil {
			return nil, err
		}
		req := app.TablesRequest{ReplyTo: in.ReplyTo, SendAt: at, IdempotencyKey: in.IdempotencyKey}
		for _, t := range in.Tables {
			req.Tables = append(req.Tables, engine.Table(t))
		}
		return svc.TablesSend(ctx, g, in.Account, in.Chat, req)
	})
	tool(s, &mcp.Tool{
		Name: "draft_save", Title: "Leave a draft",
		Description: "Leaves text in the chat's input field, unsent, for the person to look over.",
		Annotations: changes(true),
	}, func(ctx context.Context, in draftArgs) (any, error) {
		return svc.DraftSave(ctx, g, in.Account, in.Chat, app.DraftRequest{Text: in.Text, ReplyTo: in.ReplyTo, Replace: in.Replace})
	})
	tool(s, &mcp.Tool{
		Name: "draft_clear", Title: "Clear a draft",
		Description: "Removes the chat's draft. Only when the person asks.",
		Annotations: changes(true),
	}, func(ctx context.Context, in toChat) (any, error) { return svc.DraftClear(ctx, g, in.Account, in.Chat) })
	tool(s, &mcp.Tool{
		Name: "show_typing", Title: "Show \"typing…\"",
		Description: "Shows the other side that the person is typing, for some seconds.",
		Annotations: changes(false),
	}, func(ctx context.Context, in typingArgs) (any, error) {
		return svc.ShowDoing(ctx, g, in.Account, in.Chat, app.DoingRequest{As: in.As, Seconds: in.Seconds})
	})
	tool(s, &mcp.Tool{
		Name: "unpin_all", Title: "Unpin every message",
		Description: "Unpins every message, for everyone. Only when the person asks.",
		Annotations: changes(true),
	}, func(ctx context.Context, in toChat) (any, error) { return svc.UnpinAll(ctx, g, in.Account, in.Chat) })
	tool(s, &mcp.Tool{
		Name: "poll_close", Title: "Close a poll",
		Description: "Ends a poll the account sent, for good.",
		Annotations: changes(true),
	}, func(ctx context.Context, in toMessage) (any, error) {
		return svc.PollClose(ctx, g, in.Account, in.Chat, in.MessageID)
	})
	tool(s, &mcp.Tool{
		Name: "link_preview", Title: "Preview a link",
		Description: "Title and description of a public link. Telegram fetches the page: put nothing private in the link." + others,
		Annotations: looks(),
	}, func(ctx context.Context, in linkArgs) (any, error) {
		return svc.LinkPreview(ctx, g, in.Account, app.LinkQuery{URL: in.URL})
	})
	if !g.Can(policy.ScopeInteract) {
		return
	}
	tool(s, &mcp.Tool{
		Name: "inline_query", Title: "Ask an inline bot",
		Description: "What a bot offers for a query typed after its name, such as GIFs. The bot sees the query; nothing is " +
			"sent." + others,
		Annotations: looks(),
	}, func(ctx context.Context, in inlineArgs) (any, error) {
		return svc.InlineQuery(ctx, g, in.Account, in.Chat, app.InlineRequest{Bot: in.Bot, Query: in.Query, Cursor: in.Cursor})
	})
	tool(s, &mcp.Tool{
		Name: "inline_send", Title: "Send an inline result",
		Description: "Sends one result of inline_query." + asked,
		Annotations: sends(),
	}, func(ctx context.Context, in inlineSendArgs) (any, error) {
		at, err := in.time()
		if err != nil {
			return nil, err
		}
		return svc.InlineSend(ctx, g, in.Account, in.Chat, app.InlineSendRequest{Bot: in.Bot, Query: in.Query, ResultID: in.ResultID, Title: in.Title,
			ReplyTo: in.ReplyTo, SendAt: at, IdempotencyKey: in.IdempotencyKey})
	})
}

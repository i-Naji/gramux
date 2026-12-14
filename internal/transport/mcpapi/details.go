package mcpapi

import (
	"context"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// onChat is a chat of the read list, as the tools below name it.
type onChat struct {
	Account string `json:"account" jsonschema:"the Telegram account"`
	Chat    string `json:"chat" jsonschema:"id, such as user:123"`
}

// onMessage is one message of it.
type onMessage struct {
	onChat
	MessageID int `json:"message_id"`
}

type threadArgs struct {
	onChat
	MessageID int `json:"message_id" jsonschema:"of the post, or the topic's id"`
	BeforeID  int `json:"before_id,omitempty" jsonschema:"older than this id"`
	AfterID   int `json:"after_id,omitempty" jsonschema:"newer than this id"`
	Limit     int `json:"limit,omitempty" jsonschema:"default 20, at most 100"`
	outputArgs
}

type topicsArgs struct {
	onChat
	Text   string `json:"q,omitempty" jsonschema:"in the title"`
	Cursor string `json:"cursor,omitempty" jsonschema:"next of the page before"`
	Limit  int    `json:"limit,omitempty" jsonschema:"default 50, at most 100"`
}

type photosArgs struct {
	onChat
	Limit int `json:"limit,omitempty" jsonschema:"default 20, at most 100"`
}

type photoArgs struct {
	onChat
	Photo string `json:"photo"`
}

type commonArgs struct {
	onChat
	After string `json:"after,omitempty" jsonschema:"last chat id of the page before"`
	Limit int    `json:"limit,omitempty" jsonschema:"default 20, at most 100"`
}

type reactionsArgs struct {
	onMessage
	Cursor string `json:"cursor,omitempty" jsonschema:"next of the page before"`
	Limit  int    `json:"limit,omitempty" jsonschema:"default 50, at most 100"`
}

type unseenArgs struct {
	onChat
	What  string `json:"what" jsonschema:"mentions or reactions"`
	Limit int    `json:"limit,omitempty" jsonschema:"default 30, at most 100"`
	outputArgs
}

type postsArgs struct {
	Account string `json:"account" jsonschema:"the Telegram account"`
	Hashtag string `json:"hashtag"`
	Cursor  string `json:"cursor,omitempty" jsonschema:"next of the page before"`
	Limit   int    `json:"limit,omitempty" jsonschema:"default 20, at most 100"`
}

type savedArgs struct {
	onChat
	Cursor string `json:"cursor,omitempty" jsonschema:"next of the page before"`
	Limit  int    `json:"limit,omitempty" jsonschema:"default 50, at most 100"`
}

type savedReadArgs struct {
	onChat
	From     string `json:"from" jsonschema:"id from saved_chats"`
	BeforeID int    `json:"before_id,omitempty" jsonschema:"older than this id"`
	AfterID  int    `json:"after_id,omitempty" jsonschema:"newer than this id"`
	Limit    int    `json:"limit,omitempty" jsonschema:"default 20, at most 100"`
	outputArgs
}

type exportArgs struct {
	onChat
	BeforeID int `json:"before_id,omitempty" jsonschema:"older than this id"`
	AfterID  int `json:"after_id,omitempty" jsonschema:"newer than this id"`
	Max      int `json:"max_messages,omitempty" jsonschema:"default 5000, at most 50000"`
}

// looks is the annotation of a tool that only reads from Telegram.
func looks() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: yes()}
}

// saves is the annotation of a tool that writes a file on this machine.
func saves() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: no(), OpenWorldHint: yes()}
}

// detailTools offers what looks closer at a chat, a person or a message.
func detailTools(s *toolbox, svc *app.Service, g policy.Grant) {
	if g.Can(policy.ScopeResearch) && g.Can(policy.ScopeEvidence) && len(g.Sources) == 0 {
		tool(s, &mcp.Tool{
			Name:        "posts_search",
			Title:       "Find public posts by hashtag",
			Description: "Posts of any public channel with a hashtag, with links." + others,
			Annotations: looks(),
		}, func(ctx context.Context, in postsArgs) (any, error) {
			return svc.PostSearch(ctx, g, in.Account, app.PostQuery{Hashtag: in.Hashtag, Cursor: in.Cursor, Limit: in.Limit})
		})
	}
	if g.Can(policy.ScopeFiles) {
		tool(s, &mcp.Tool{
			Name:        "profile_photo_save",
			Title:       "Save a profile photo",
			Description: "Saves a photo of profile_photos to the files folder and returns its path.",
			Annotations: saves(),
		}, func(ctx context.Context, in photoArgs) (any, error) {
			return svc.SaveProfilePhoto(ctx, g, in.Account, in.Chat, in.Photo)
		})
	}
	if !g.Can(policy.ScopeRead) {
		return
	}
	if g.Can(policy.ScopeFiles) {
		tool(s, &mcp.Tool{
			Name:  "chat_export",
			Title: "Export a chat to a file",
			Description: "Writes messages to a file, one JSON object a line, and returns its path. While complete is false, call " +
				"again with next_before_id as before_id, or next_after_id as after_id.",
			Annotations: saves(),
		}, func(ctx context.Context, in exportArgs) (any, error) {
			return svc.ChatExport(ctx, g, in.Account, in.Chat, app.ExportRequest{BeforeID: in.BeforeID, AfterID: in.AfterID, Max: in.Max})
		})
	}
	if g.Can(policy.ScopeChats) {
		tool(s, &mcp.Tool{
			Name:        "common_chats",
			Title:       "Groups in common with a person",
			Description: "Groups the person and this contact are both in.",
			Annotations: looks(),
		}, func(ctx context.Context, in commonArgs) (any, error) {
			return svc.CommonChats(ctx, g, in.Account, in.Chat, app.CommonQuery{After: in.After, Limit: in.Limit})
		})
	}
	tool(s, &mcp.Tool{
		Name:        "thread_read",
		Title:       "Read comments or a topic",
		Description: "Comments under a channel's post, or the messages of a topic, oldest first." + others,
		Annotations: looks(),
	}, func(ctx context.Context, in threadArgs) (any, error) {
		return svc.ThreadRead(ctx, g, in.Account, in.Chat, in.MessageID, app.HistoryQuery{BeforeID: in.BeforeID, AfterID: in.AfterID, Limit: in.Limit})
	})
	tool(s, &mcp.Tool{
		Name:        "topics_list",
		Title:       "List a forum's topics",
		Description: "A forum's topics and what is unread in each; read one with thread_read.",
		Annotations: looks(),
	}, func(ctx context.Context, in topicsArgs) (any, error) {
		return svc.TopicList(ctx, g, in.Account, in.Chat, app.TopicQuery{Text: in.Text, Cursor: in.Cursor, Limit: in.Limit})
	})
	tool(s, &mcp.Tool{
		Name:        "chat_info",
		Title:       "About a person or chat",
		Description: "About text, members, linked chat, or when a person was last seen.",
		Annotations: looks(),
	}, func(ctx context.Context, in onChat) (any, error) {
		return svc.ChatInfo(ctx, g, in.Account, in.Chat)
	})
	tool(s, &mcp.Tool{
		Name:        "profile_photos",
		Title:       "List profile photos",
		Description: "A person's profile photos by id and date, newest first.",
		Annotations: looks(),
	}, func(ctx context.Context, in photosArgs) (any, error) {
		return svc.ProfilePhotos(ctx, g, in.Account, in.Chat, app.PhotosQuery{Limit: in.Limit})
	})
	tool(s, &mcp.Tool{
		Name:        "message_readers",
		Title:       "Was a message read",
		Description: "Whether a message the person sent was read, when or by whom.",
		Annotations: looks(),
	}, func(ctx context.Context, in onMessage) (any, error) {
		return svc.MessageReaders(ctx, g, in.Account, in.Chat, in.MessageID)
	})
	tool(s, &mcp.Tool{
		Name:        "message_reactions",
		Title:       "Who reacted to a message",
		Description: "Who reacted to a message, and how.",
		Annotations: looks(),
	}, func(ctx context.Context, in reactionsArgs) (any, error) {
		return svc.MessageReactions(ctx, g, in.Account, in.Chat, in.MessageID, app.ReactionsQuery{Cursor: in.Cursor, Limit: in.Limit})
	})
	tool(s, &mcp.Tool{
		Name:        "unseen_list",
		Title:       "Unseen mentions or reactions",
		Description: "Messages with mentions or reactions the person has not seen. They stay unseen." + others,
		Annotations: looks(),
	}, func(ctx context.Context, in unseenArgs) (any, error) {
		return svc.UnseenList(ctx, g, in.Account, in.Chat, app.UnseenQuery{What: in.What, Limit: in.Limit})
	})
	tool(s, &mcp.Tool{
		Name:        "saved_chats",
		Title:       "List what Saved Messages holds",
		Description: "What Saved Messages holds, by the chat it came from. chat is the person's own.",
		Annotations: looks(),
	}, func(ctx context.Context, in savedArgs) (any, error) {
		return svc.SavedList(ctx, g, in.Account, in.Chat, app.SavedQuery{Cursor: in.Cursor, Limit: in.Limit})
	})
	tool(s, &mcp.Tool{
		Name:        "saved_read",
		Title:       "Read what was saved from a chat",
		Description: "The Saved Messages that came from one chat.",
		Annotations: looks(),
	}, func(ctx context.Context, in savedReadArgs) (any, error) {
		return svc.SavedRead(ctx, g, in.Account, in.Chat, in.From, app.HistoryQuery{BeforeID: in.BeforeID, AfterID: in.AfterID, Limit: in.Limit})
	})
}

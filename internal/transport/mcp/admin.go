package mcpapi

import (
	"context"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
)

type contactsManageArgs struct {
	Account   string `json:"account,omitempty"`
	Op        string `json:"op" jsonschema:"add, delete, block, unblock or blocked"`
	User      string `json:"user,omitempty" jsonschema:"a person, user:123"`
	Phone     string `json:"phone,omitempty" jsonschema:"for add: with country code"`
	FirstName string `json:"first_name,omitempty"`
	LastName  string `json:"last_name,omitempty"`
}

type foldersManageArgs struct {
	Account  string   `json:"account,omitempty"`
	Op       string   `json:"op" jsonschema:"list, create, edit or delete"`
	FolderID int      `json:"folder_id,omitempty"`
	Title    string   `json:"title,omitempty"`
	Chats    []string `json:"chats,omitempty" jsonschema:"the chats it holds; replaces them on edit"`
}

type chatManageArgs struct {
	Account string   `json:"account,omitempty"`
	Op      string   `json:"op" jsonschema:"create, edit, members, invite_create, invites, invite_revoke, join_requests, join_approve, join_decline, ban, unban, kick, promote, demote, slow_mode or admin_log"`
	Chat    string   `json:"chat,omitempty" jsonschema:"on the send list; not for create"`
	User    string   `json:"user,omitempty" jsonschema:"a person, user:123"`
	Users   []string `json:"users,omitempty" jsonschema:"create: people to add"`
	Title   string   `json:"title,omitempty"`
	About   string   `json:"about,omitempty"`
	Kind    string   `json:"kind,omitempty" jsonschema:"create: group, supergroup, channel or forum"`
	Seconds int      `json:"seconds,omitempty" jsonschema:"slow_mode: 0, 10, 30, 60, 300, 900 or 3600"`
	Until   string   `json:"until,omitempty" jsonschema:"ban or invite_create: RFC 3339 or a span such as 7d; none is for ever"`
	Link    string   `json:"link,omitempty"`
	Limit   int      `json:"limit,omitempty"`
	Request bool     `json:"request,omitempty" jsonschema:"invite_create: joining needs approval"`
	Rank    string   `json:"rank,omitempty"`
}

type topicManageArgs struct {
	Account string `json:"account,omitempty"`
	Op      string `json:"op" jsonschema:"create, edit, close or reopen"`
	Chat    string `json:"chat"`
	TopicID int    `json:"topic_id,omitempty"`
	Title   string `json:"title,omitempty"`
}

type extrasArgs struct {
	Account string `json:"account,omitempty"`
	Op      string `json:"op" jsonschema:"stories, story_post, stickers, sticker_send, stars, gifts or boosts"`
	Chat    string `json:"chat,omitempty" jsonschema:"stories, boosts, sticker_send: a chat on the send list"`
	Set     string `json:"set,omitempty" jsonschema:"sticker_send: a set's short name, from stickers"`
	Index   int    `json:"index,omitempty"`
	Emoji   string `json:"emoji,omitempty" jsonschema:"sticker_send: the sticker for this emoji"`
	Path    string `json:"path,omitempty" jsonschema:"story_post: a photo or video in the files folder"`
	Data    string `json:"data,omitempty" jsonschema:"story_post: or base64"`
	Name    string `json:"name,omitempty"`
	Caption string `json:"caption,omitempty"`
	Who     string `json:"who,omitempty" jsonschema:"story_post: everybody, contacts (default) or close_friends"`
	Limit   int    `json:"limit,omitempty"`
}

type profileManageArgs struct {
	Account   string   `json:"account,omitempty"`
	Op        string   `json:"op" jsonschema:"set, sessions, session_end, privacy or privacy_set"`
	FirstName string   `json:"first_name,omitempty"`
	LastName  string   `json:"last_name,omitempty"`
	About     string   `json:"about,omitempty"`
	Session   string   `json:"session,omitempty" jsonschema:"session_end: an id from sessions"`
	Key       string   `json:"key,omitempty" jsonschema:"privacy: last_seen, phone_number, profile_photo, bio, forwards, calls, groups, voice_messages, birthday, find_by_phone"`
	Value     string   `json:"value,omitempty" jsonschema:"privacy_set: everybody, contacts or nobody"`
	Allow     []string `json:"allow,omitempty" jsonschema:"privacy_set: people or groups to add as allowed"`
	Disallow  []string `json:"disallow,omitempty" jsonschema:"privacy_set: people or groups to add as not allowed"`
	Clear     []string `json:"clear,omitempty" jsonschema:"privacy_set: take these out of the exceptions"`
}

// adminTools manage the account. They are offered only with the admin
// scope, which is never given by default.
func adminTools(s *toolbox, svc *app.Service, g app.Grant) {
	if !g.Can(app.ScopeAdmin) {
		return
	}
	run := func(ctx context.Context, account string, op engine.AdminOp) (any, error) {
		return svc.Admin(ctx, g, account, op)
	}
	names := func(op string, m map[string]string) string {
		if v, ok := m[op]; ok {
			return v
		}
		return op
	}
	write := &mcp.ToolAnnotations{DestructiveHint: yes(), OpenWorldHint: yes()}
	tool(s, &mcp.Tool{Name: "contacts_manage", Title: "Manage contacts",
		Description: "Add (by user or phone), delete, block or unblock a person, or list the blocked. Each change is audited.", Annotations: write},
		func(ctx context.Context, in contactsManageArgs) (any, error) {
			return run(ctx, in.Account, engine.AdminOp{Op: names(in.Op, map[string]string{"add": "contact_add", "delete": "contact_delete"}),
				User: in.User, Phone: in.Phone, FirstName: in.FirstName, LastName: in.LastName})
		})
	tool(s, &mcp.Tool{Name: "folders_manage", Title: "Manage chat folders",
		Description: "List the account's chat folders, or create, edit (title, chats) or delete one.", Annotations: write},
		func(ctx context.Context, in foldersManageArgs) (any, error) {
			return run(ctx, in.Account, engine.AdminOp{Op: names(in.Op, map[string]string{"list": "folders", "create": "folder_create", "edit": "folder_edit", "delete": "folder_delete"}),
				FolderID: in.FolderID, Title: in.Title, Chats: in.Chats})
		})
	tool(s, &mcp.Tool{Name: "chat_manage", Title: "Manage groups and channels",
		Description: "Create a group or channel; in a chat of the send list, edit its title or about, list members, invite links and " +
			"join requests, approve or decline them, ban, unban, kick, promote or demote a member, set slow mode, or read the admin log.", Annotations: write},
		func(ctx context.Context, in chatManageArgs) (any, error) {
			var until time.Time
			if in.Until != "" {
				parsed, err := app.ParseWhen("until", in.Until, time.Now())
				if err != nil {
					return nil, err
				}
				// A span counts forward from now here.
				if parsed.Before(time.Now()) {
					parsed = time.Now().Add(time.Since(parsed))
				}
				until = parsed
			}
			return run(ctx, in.Account, engine.AdminOp{Op: names(in.Op, map[string]string{"create": "group_create"}), Chat: in.Chat, User: in.User,
				Users: in.Users, Title: in.Title, About: in.About, Kind: in.Kind, Seconds: in.Seconds, Until: until, Link: in.Link,
				Limit: in.Limit, Request: in.Request, Rank: in.Rank})
		})
	tool(s, &mcp.Tool{Name: "topic_manage", Title: "Manage forum topics",
		Description: "Create, rename, close or reopen a topic of a forum group on the send list.", Annotations: write},
		func(ctx context.Context, in topicManageArgs) (any, error) {
			return run(ctx, in.Account, engine.AdminOp{Op: "topic_" + in.Op, Chat: in.Chat, TopicID: in.TopicID, Title: in.Title})
		})
	tool(s, &mcp.Tool{Name: "extras_manage", Title: "Stories, stickers, stars, gifts, boosts",
		Description: "Read a chat's stories, or post the account's own; list sticker sets or send a sticker to a chat on the send list; " +
			"the stars balance and saved gifts; a channel's boost level.", Annotations: write},
		func(ctx context.Context, in extrasArgs) (any, error) {
			return run(ctx, in.Account, engine.AdminOp{Op: in.Op, Chat: in.Chat, Set: in.Set, Index: in.Index, Emoji: in.Emoji,
				Path: in.Path, Data: in.Data, Name: in.Name, Title: in.Caption, Value: in.Who, Limit: in.Limit})
		})
	tool(s, &mcp.Tool{Name: "profile_manage", Title: "Profile, privacy and sessions",
		Description: "Set the account's name or bio; read privacy settings or change one as a diff (only what is named changes); list sessions or end one other than Gramux's own.", Annotations: write},
		func(ctx context.Context, in profileManageArgs) (any, error) {
			return run(ctx, in.Account, engine.AdminOp{Op: names(in.Op, map[string]string{"set": "profile_set"}), FirstName: in.FirstName,
				LastName: in.LastName, About: in.About, Session: in.Session, Key: in.Key, Value: in.Value, Allow: in.Allow, Disallow: in.Disallow, Clear: in.Clear})
		})
}

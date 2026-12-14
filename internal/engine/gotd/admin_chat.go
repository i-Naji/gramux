package gotd

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
)

func (e *Engine) groupCreate(ctx context.Context, c *Client, op engine.AdminOp) (engine.AdminResult, error) {
	var res tg.UpdatesClass
	var err error
	switch op.Kind {
	case "group":
		var users []tg.InputUserClass
		for _, id := range op.Users {
			u, err := c.person(ctx, id)
			if err != nil {
				return engine.AdminResult{}, err
			}
			users = append(users, u)
		}
		var invited *tg.MessagesInvitedUsers
		invited, err = c.API.MessagesCreateChat(ctx, &tg.MessagesCreateChatRequest{Users: users, Title: op.Title})
		if err == nil {
			res = invited.Updates
		}
	default:
		res, err = c.API.ChannelsCreateChannel(ctx, &tg.ChannelsCreateChannelRequest{Title: op.Title, About: op.About,
			Broadcast: op.Kind == "channel", Megagroup: op.Kind != "channel", Forum: op.Kind == "forum"})
	}
	if err != nil {
		return engine.AdminResult{}, classify(err)
	}
	if u, ok := res.(*tg.Updates); ok {
		// It exists by now. What is not remembered is met again in the chat list.
		c.logged("group_create: remembering the chat", c.remember(ctx, index(u.Users, u.Chats)))
		for _, ch := range u.Chats {
			switch v := ch.(type) {
			case *tg.Chat:
				return engine.AdminResult{Done: "created", Chat: chatID(chats.Group, v.ID)}, nil
			case *tg.Channel:
				return engine.AdminResult{Done: "created", Chat: chatID(chats.Channel, v.ID)}, nil
			}
		}
	}
	return engine.AdminResult{Done: "created"}, nil
}

func (e *Engine) chatAdmin(ctx context.Context, c *Client, in tg.InputPeerClass, op engine.AdminOp) (engine.AdminResult, error) {
	if _, person := in.(*tg.InputPeerUser); person && op.Op != "stories" && op.Op != "sticker_send" {
		return engine.AdminResult{}, fmt.Errorf("%w: %s works in groups and channels, not in a chat with a person", engine.ErrRejected, op.Op)
	}
	channel, isChannel := channelOf(in)
	needChannel := func() error {
		if !isChannel {
			return fmt.Errorf("%w: %s works in supergroups and channels", engine.ErrRejected, op.Op)
		}
		return nil
	}
	done := func(what string, err error) (engine.AdminResult, error) {
		return engine.AdminResult{Done: what, Chat: op.Chat}, classify(err)
	}
	switch op.Op {
	case "edit":
		if op.Title != "" {
			var err error
			if isChannel {
				_, err = c.API.ChannelsEditTitle(ctx, &tg.ChannelsEditTitleRequest{Channel: channel, Title: op.Title})
			} else if ch, ok := in.(*tg.InputPeerChat); ok {
				_, err = c.API.MessagesEditChatTitle(ctx, &tg.MessagesEditChatTitleRequest{ChatID: ch.ChatID, Title: op.Title})
			}
			if err != nil {
				return done("", err)
			}
		}
		if op.About != "" {
			_, err := c.API.MessagesEditChatAbout(ctx, &tg.MessagesEditChatAboutRequest{Peer: in, About: op.About})
			if err != nil && op.Title != "" {
				return engine.AdminResult{}, &engine.PartlyDone{Done: []string{"title changed"}, Left: "about not changed", Err: classify(err)}
			}
			return done("edited", err)
		}
		return done("edited", nil)
	case "members":
		if err := needChannel(); err != nil {
			return engine.AdminResult{}, err
		}
		res, err := c.API.ChannelsGetParticipants(ctx, &tg.ChannelsGetParticipantsRequest{Channel: channel, Filter: &tg.ChannelParticipantsRecent{}, Limit: limitOf(op.Limit)})
		if err != nil {
			return done("", err)
		}
		parts, ok := res.(*tg.ChannelsChannelParticipants)
		if !ok {
			return engine.AdminResult{Done: "listed", Chat: op.Chat, Items: []engine.AdminItem{}}, nil
		}
		ents := index(parts.Users, parts.Chats)
		_ = c.remember(ctx, ents)
		out := engine.AdminResult{Done: "listed", Chat: op.Chat, Items: []engine.AdminItem{}}
		for _, p := range parts.Participants {
			item := engine.AdminItem{Role: "member"}
			var peer tg.PeerClass
			switch v := p.(type) {
			case *tg.ChannelParticipant:
				peer, item.Date = &tg.PeerUser{UserID: v.UserID}, time.Unix(int64(v.Date), 0).UTC()
			case *tg.ChannelParticipantSelf:
				peer, item.Date, item.Role = &tg.PeerUser{UserID: v.UserID}, time.Unix(int64(v.Date), 0).UTC(), "you"
			case *tg.ChannelParticipantCreator:
				peer, item.Role = &tg.PeerUser{UserID: v.UserID}, "creator"
			case *tg.ChannelParticipantAdmin:
				peer, item.Role, item.Detail = &tg.PeerUser{UserID: v.UserID}, "admin", v.Rank
			case *tg.ChannelParticipantBanned:
				peer, item.Role = v.Peer, "restricted"
			case *tg.ChannelParticipantLeft:
				peer, item.Role = v.Peer, "left"
			}
			if d := ents.describe(peer); d != nil {
				item.ID, item.Name, item.Username = chatID(d.Kind, d.PeerID), d.Title, d.Username
			}
			out.Items = append(out.Items, item)
		}
		return out, nil
	case "invite_create":
		req := &tg.MessagesExportChatInviteRequest{Peer: in, RequestNeeded: op.Request}
		if !op.Until.IsZero() {
			req.SetExpireDate(unixOr0(op.Until))
		}
		if op.Limit > 0 && !op.Request {
			req.SetUsageLimit(op.Limit)
		}
		if op.Title != "" {
			req.SetTitle(op.Title)
		}
		res, err := c.API.MessagesExportChatInvite(ctx, req)
		if err != nil {
			return done("", err)
		}
		link := ""
		if inv, ok := res.(*tg.ChatInviteExported); ok {
			link = inv.Link
		}
		return engine.AdminResult{Done: "created", Chat: op.Chat, Link: link}, nil
	case "invites":
		res, err := c.API.MessagesGetExportedChatInvites(ctx, &tg.MessagesGetExportedChatInvitesRequest{Peer: in, AdminID: &tg.InputUserSelf{}, Limit: limitOf(op.Limit)})
		if err != nil {
			return done("", err)
		}
		out := engine.AdminResult{Done: "listed", Chat: op.Chat, Items: []engine.AdminItem{}}
		for _, i := range res.Invites {
			if inv, ok := i.(*tg.ChatInviteExported); ok {
				detail := fmt.Sprintf("%d joined", inv.Usage)
				if inv.Revoked {
					detail += ", revoked"
				}
				if inv.RequestNeeded {
					detail += ", needs approval"
				}
				out.Items = append(out.Items, engine.AdminItem{ID: inv.Link, Name: inv.Title, Date: time.Unix(int64(inv.Date), 0).UTC(), Detail: detail})
			}
		}
		return out, nil
	case "invite_revoke":
		_, err := c.API.MessagesEditExportedChatInvite(ctx, &tg.MessagesEditExportedChatInviteRequest{Peer: in, Link: op.Link, Revoked: true})
		return done("revoked", err)
	case "join_requests":
		res, err := c.API.MessagesGetChatInviteImporters(ctx, &tg.MessagesGetChatInviteImportersRequest{Requested: true, Peer: in, OffsetUser: &tg.InputUserEmpty{}, Limit: limitOf(op.Limit)})
		if err != nil {
			return done("", err)
		}
		ents := index(res.Users, nil)
		_ = c.remember(ctx, ents)
		out := engine.AdminResult{Done: "listed", Chat: op.Chat, Items: []engine.AdminItem{}}
		for _, imp := range res.Importers {
			item := engine.AdminItem{Date: time.Unix(int64(imp.Date), 0).UTC(), Detail: imp.About}
			if d := ents.describe(&tg.PeerUser{UserID: imp.UserID}); d != nil {
				item.ID, item.Name, item.Username = chatID(d.Kind, d.PeerID), d.Title, d.Username
			}
			out.Items = append(out.Items, item)
		}
		return out, nil
	case "join_approve", "join_decline":
		u, err := c.person(ctx, op.User)
		if err != nil {
			return engine.AdminResult{}, err
		}
		_, err = c.API.MessagesHideChatJoinRequest(ctx, &tg.MessagesHideChatJoinRequestRequest{Approved: op.Op == "join_approve", Peer: in, UserID: u})
		return done(op.Op, err)
	case "ban", "unban", "kick":
		u, err := c.person(ctx, op.User)
		if err != nil {
			return engine.AdminResult{}, err
		}
		if op.OwnBan {
			if !isChannel {
				return done(engine.NoBans, nil)
			}
			stands, in, err := c.ownBan(ctx, channel, u)
			if err != nil || !stands {
				if in {
					return done(engine.StillMember, err)
				}
				return done(op.Op, err)
			}
		}
		if !isChannel {
			if op.Op == "unban" {
				return engine.AdminResult{}, fmt.Errorf("%w: a basic group has no ban list", engine.ErrRejected)
			}
			ch, isGroup := in.(*tg.InputPeerChat)
			if !isGroup {
				return engine.AdminResult{}, fmt.Errorf("%w: %s works in groups and channels", engine.ErrRejected, op.Op)
			}
			_, err = c.API.MessagesDeleteChatUser(ctx, &tg.MessagesDeleteChatUserRequest{ChatID: ch.ChatID, UserID: u})
			return done("removed", err)
		}
		peer := &tg.InputPeerUser{UserID: u.UserID, AccessHash: u.AccessHash}
		rights := tg.ChatBannedRights{ViewMessages: op.Op != "unban", UntilDate: unixOr0(op.Until)}
		_, err = c.API.ChannelsEditBanned(ctx, &tg.ChannelsEditBannedRequest{Channel: channel, Participant: peer, BannedRights: rights})
		if err == nil && op.Op == "kick" {
			// Removed, not banned: they may join again.
			if _, err := c.API.ChannelsEditBanned(once(ctx), &tg.ChannelsEditBannedRequest{Channel: channel, Participant: peer, BannedRights: tg.ChatBannedRights{}}); err != nil {
				return engine.AdminResult{}, &engine.PartlyDone{Done: []string{"banned"}, Left: "not yet unbanned", Err: classify(err)}
			}
		}
		return done(op.Op, err)
	case "promote", "demote":
		if err := needChannel(); err != nil {
			return engine.AdminResult{}, err
		}
		u, err := c.person(ctx, op.User)
		if err != nil {
			return engine.AdminResult{}, err
		}
		rights := tg.ChatAdminRights{}
		if op.Op == "promote" {
			// A moderator: no right to add admins or change the chat's info.
			rights = tg.ChatAdminRights{DeleteMessages: true, BanUsers: true, InviteUsers: true, PinMessages: true, ManageTopics: true, ManageCall: true}
		}
		_, err = c.API.ChannelsEditAdmin(ctx, &tg.ChannelsEditAdminRequest{Channel: channel, UserID: u, AdminRights: rights, Rank: op.Rank})
		return done(op.Op, err)
	case "slow_mode":
		if err := needChannel(); err != nil {
			return engine.AdminResult{}, err
		}
		_, err := c.API.ChannelsToggleSlowMode(ctx, &tg.ChannelsToggleSlowModeRequest{Channel: channel, Seconds: op.Seconds})
		return done("set", err)
	case "admin_log":
		if err := needChannel(); err != nil {
			return engine.AdminResult{}, err
		}
		res, err := c.API.ChannelsGetAdminLog(ctx, &tg.ChannelsGetAdminLogRequest{Channel: channel, Limit: limitOf(op.Limit)})
		if err != nil {
			return done("", err)
		}
		ents := index(res.Users, res.Chats)
		out := engine.AdminResult{Done: "listed", Chat: op.Chat, Items: []engine.AdminItem{}}
		for _, ev := range res.Events {
			item := engine.AdminItem{Date: time.Unix(int64(ev.Date), 0).UTC(), Detail: fmt.Sprintf("%T", ev.Action)}
			item.Detail = item.Detail[len("*tg.ChannelAdminLogEventAction"):]
			if d := ents.describe(&tg.PeerUser{UserID: ev.UserID}); d != nil {
				item.ID, item.Name = chatID(d.Kind, d.PeerID), d.Title
			}
			out.Items = append(out.Items, item)
		}
		return out, nil
	case "stories":
		res, err := c.API.StoriesGetPeerStories(ctx, in)
		if err != nil {
			return done("", err)
		}
		out := engine.AdminResult{Done: "listed", Chat: op.Chat, Items: []engine.AdminItem{}}
		for _, st := range res.Stories.Stories {
			if s, ok := st.(*tg.StoryItem); ok {
				item := engine.AdminItem{ID: strconv.Itoa(s.ID), Name: s.Caption, Date: time.Unix(int64(s.Date), 0).UTC(), Detail: mediaKind(s.Media)}
				if v, ok := s.GetViews(); ok {
					item.Role = fmt.Sprintf("%d views", v.ViewsCount)
				}
				out.Items = append(out.Items, item)
			}
		}
		return out, nil
	case "boosts":
		res, err := c.API.PremiumGetBoostsStatus(ctx, in)
		if err != nil {
			return done("", err)
		}
		return engine.AdminResult{Done: "listed", Chat: op.Chat, Link: res.BoostURL, Items: []engine.AdminItem{{ID: "level", Role: strconv.Itoa(res.Level),
			Detail: fmt.Sprintf("%d boosts; %d for the next level", res.Boosts, res.NextLevelBoosts)}}}, nil
	case "sticker_send":
		set, err := c.API.MessagesGetStickerSet(ctx, &tg.MessagesGetStickerSetRequest{Stickerset: &tg.InputStickerSetShortName{ShortName: op.Set}})
		if err != nil {
			return engine.AdminResult{}, notSent("read the sticker set", err)
		}
		full, ok := set.(*tg.MessagesStickerSet)
		if !ok || len(full.Documents) == 0 {
			return engine.AdminResult{}, fmt.Errorf("%w: the sticker set %s has no stickers", engine.ErrNotFound, op.Set)
		}
		pick := op.Index
		if op.Emoji != "" {
			pick = -1
			for _, pack := range full.Packs {
				if pack.Emoticon == op.Emoji && len(pack.Documents) > 0 {
					for i, d := range full.Documents {
						if d.GetID() == pack.Documents[0] {
							pick = i
						}
					}
				}
			}
			if pick < 0 {
				return engine.AdminResult{}, fmt.Errorf("%w: the set has no sticker for %s", engine.ErrNotFound, op.Emoji)
			}
		}
		if pick < 0 || pick >= len(full.Documents) {
			return engine.AdminResult{}, fmt.Errorf("%w: the set has %d stickers", engine.ErrRejected, len(full.Documents))
		}
		doc, ok := full.Documents[pick].(*tg.Document)
		if !ok {
			return engine.AdminResult{}, fmt.Errorf("%w: that sticker is gone", engine.ErrNotFound)
		}
		res, err := c.API.MessagesSendMedia(ctx, &tg.MessagesSendMediaRequest{Peer: in, Media: &tg.InputMediaDocument{ID: doc.AsInput()}, RandomID: randomID()})
		if err != nil {
			return engine.AdminResult{}, sendErr(err)
		}
		out := engine.AdminResult{Done: "sent", Chat: op.Chat}
		if u, ok := res.(*tg.Updates); ok {
			for _, up := range u.Updates {
				if m, ok := up.(*tg.UpdateMessageID); ok {
					out.ID = m.ID
				}
			}
		}
		return out, nil
	case "topic_create":
		req := &tg.MessagesCreateForumTopicRequest{Peer: in, Title: op.Title, RandomID: randomID()}
		res, err := c.API.MessagesCreateForumTopic(ctx, req)
		if err != nil {
			return engine.AdminResult{}, sendErr(err)
		}
		out := engine.AdminResult{Done: "created", Chat: op.Chat}
		if u, ok := res.(*tg.Updates); ok {
			for _, up := range u.Updates {
				if m, ok := up.(*tg.UpdateNewChannelMessage); ok {
					if msg, ok := m.Message.(*tg.MessageService); ok {
						out.ID = msg.ID
					}
				}
			}
		}
		return out, nil
	case "topic_edit", "topic_close", "topic_reopen":
		req := &tg.MessagesEditForumTopicRequest{Peer: in, TopicID: op.TopicID}
		if op.Title != "" {
			req.SetTitle(op.Title)
		}
		switch op.Op {
		case "topic_close":
			req.SetClosed(true)
		case "topic_reopen":
			req.SetClosed(false)
		}
		_, err := c.API.MessagesEditForumTopic(ctx, req)
		return done(op.Op, err)
	}
	return engine.AdminResult{}, fmt.Errorf("%w: no operation %q", engine.ErrRejected, op.Op)
}

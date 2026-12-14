package gotd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
)

var _ engine.Details = (*Engine)(nil)

// person addresses a chat with a person or a bot; any other is ErrRejected.
func (e *Engine) person(ctx context.Context, a engine.Account, chatID string) (*Client, *tg.InputUser, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return nil, nil, err
	}
	u, ok := in.(*tg.InputPeerUser)
	if !ok {
		return nil, nil, fmt.Errorf("%w: %s is not a person", engine.ErrRejected, chatID)
	}
	return c, &tg.InputUser{UserID: u.UserID, AccessHash: u.AccessHash}, nil
}

func at(unix int) time.Time {
	if unix <= 0 {
		return time.Time{}
	}
	return time.Unix(int64(unix), 0).UTC()
}

// ChatInfo implements engine.Details with users.getFullUser,
// channels.getFullChannel or, for a basic group, messages.getFullChat.
func (e *Engine) ChatInfo(ctx context.Context, a engine.Account, chat string) (engine.ChatInfo, error) {
	c, in, err := e.target(ctx, a, chat)
	if err != nil {
		return engine.ChatInfo{}, err
	}
	out := engine.ChatInfo{ID: chat}
	var ents entities
	var peer tg.PeerClass
	switch v := in.(type) {
	case *tg.InputPeerUser:
		res, err := c.API.UsersGetFullUser(ctx, &tg.InputUser{UserID: v.UserID, AccessHash: v.AccessHash})
		if err != nil {
			return engine.ChatInfo{}, classify(err)
		}
		ents, peer = index(res.Users, res.Chats), &tg.PeerUser{UserID: v.UserID}
		full := res.FullUser
		out.About, out.PinnedID, out.CommonChats, out.Blocked = full.About, full.PinnedMsgID, full.CommonChatsCount, full.Blocked
		if u, ok := ents.users[v.UserID]; ok {
			out.Contact, out.Verified, out.Warning = u.Contact, u.Verified, warning(u.Scam, u.Fake)
			if !u.Bot {
				out.LastSeen, out.LastSeenAt = lastSeen(u.Status)
			}
		}
	case *tg.InputPeerChannel:
		res, err := c.API.ChannelsGetFullChannel(ctx, &tg.InputChannel{ChannelID: v.ChannelID, AccessHash: v.AccessHash})
		if err != nil {
			return engine.ChatInfo{}, classify(err)
		}
		ents, peer = index(res.Users, res.Chats), &tg.PeerChannel{ChannelID: v.ChannelID}
		if full, ok := res.FullChat.(*tg.ChannelFull); ok {
			out.About, out.PinnedID, out.SlowMode = full.About, full.PinnedMsgID, full.SlowmodeSeconds
			out.Members, out.Online = full.ParticipantsCount, full.OnlineCount
			if full.LinkedChatID != 0 {
				out.LinkedChat = chatID(chats.Channel, full.LinkedChatID)
			}
		}
		if ch, ok := ents.chans[v.ChannelID]; ok {
			out.Forum, out.Verified, out.Warning = ch.Forum, ch.Verified, warning(ch.Scam, ch.Fake)
		}
	case *tg.InputPeerChat:
		res, err := c.API.MessagesGetFullChat(ctx, v.ChatID)
		if err != nil {
			return engine.ChatInfo{}, classify(err)
		}
		ents, peer = index(res.Users, res.Chats), &tg.PeerChat{ChatID: v.ChatID}
		if full, ok := res.FullChat.(*tg.ChatFull); ok {
			out.About, out.PinnedID = full.About, full.PinnedMsgID
		}
		if ch, ok := ents.chats[v.ChatID]; ok {
			out.Members = ch.ParticipantsCount
		}
	}
	if err := c.remember(ctx, ents); err != nil {
		return engine.ChatInfo{}, err
	}
	if ch := ents.describe(peer); ch != nil {
		out.Kind, out.Title, out.Username = ch.Kind, ch.Title, ch.Username
	}
	return out, nil
}

func warning(scam, fake bool) string {
	switch {
	case scam:
		return "scam"
	case fake:
		return "fake"
	}
	return ""
}

func lastSeen(s tg.UserStatusClass) (string, time.Time) {
	switch v := s.(type) {
	case *tg.UserStatusOnline:
		return engine.SeenOnline, time.Time{}
	case *tg.UserStatusOffline:
		return engine.SeenAt, at(v.WasOnline)
	case *tg.UserStatusRecently:
		return engine.SeenRecent, time.Time{}
	case *tg.UserStatusLastWeek:
		return engine.SeenInWeek, time.Time{}
	case *tg.UserStatusLastMonth:
		return engine.SeenInMonth, time.Time{}
	}
	return engine.SeenLongAgo, time.Time{}
}

// photosOf unpacks a list of photos and how many there are in all.
func photosOf(res tg.PhotosPhotosClass) (list []tg.PhotoClass, total int) {
	switch v := res.(type) {
	case *tg.PhotosPhotos:
		return v.Photos, len(v.Photos)
	case *tg.PhotosPhotosSlice:
		return v.Photos, v.Count
	}
	return nil, 0
}

// ProfilePhotos implements engine.Details with photos.getUserPhotos.
func (e *Engine) ProfilePhotos(ctx context.Context, a engine.Account, chat string, limit int) ([]engine.ProfilePhoto, int, error) {
	c, user, err := e.person(ctx, a, chat)
	if err != nil {
		return nil, 0, err
	}
	res, err := c.API.PhotosGetUserPhotos(ctx, &tg.PhotosGetUserPhotosRequest{UserID: user, Limit: pageOf(limit)})
	if err != nil {
		return nil, 0, classify(err)
	}
	list, total := photosOf(res)
	out := []engine.ProfilePhoto{}
	for _, pc := range list {
		if p, ok := pc.(*tg.Photo); ok {
			out = append(out, engine.ProfilePhoto{ID: strconv.FormatInt(p.ID, 10), Date: at(p.Date)})
		}
	}
	return out, total, nil
}

// DownloadProfilePhoto implements engine.Details. The photo is looked for
// among the newest, which also makes its file reference fresh; an older one
// is asked for by its ID, with an offset of -1, as TDLib does. Asked so for
// the newest photo Telegram can answer with nothing.
func (e *Engine) DownloadProfilePhoto(ctx context.Context, a engine.Account, chat, photoID string, max int64, w io.Writer) (engine.FileInfo, error) {
	missing := fmt.Errorf("%w: no profile photo %s of %s", engine.ErrNotFound, photoID, chat)
	id, err := strconv.ParseInt(photoID, 10, 64)
	if err != nil {
		return engine.FileInfo{}, missing
	}
	c, user, err := e.person(ctx, a, chat)
	if err != nil {
		return engine.FileInfo{}, err
	}
	for _, req := range []*tg.PhotosGetUserPhotosRequest{{UserID: user, Limit: 100}, {UserID: user, Offset: -1, MaxID: id, Limit: 1}} {
		res, err := c.API.PhotosGetUserPhotos(ctx, req)
		if err != nil {
			return engine.FileInfo{}, classify(err)
		}
		list, _ := photosOf(res)
		for _, pc := range list {
			p, ok := pc.(*tg.Photo)
			if !ok || p.ID != id {
				continue
			}
			loc, info, ok := photoFile(p)
			if !ok {
				return engine.FileInfo{}, missing
			}
			if info.Size > max {
				return info, fmt.Errorf("%w: %d bytes, the limit is %d", engine.ErrTooLarge, info.Size, max)
			}
			return info, fetch(ctx, downloader.NewDownloader().Download(c.API, loc), max, w)
		}
	}
	return engine.FileInfo{}, missing
}

// CommonChats implements engine.Details with messages.getCommonChats.
func (e *Engine) CommonChats(ctx context.Context, a engine.Account, chat, afterID string, limit int) ([]engine.Found, error) {
	c, user, err := e.person(ctx, a, chat)
	if err != nil {
		return nil, err
	}
	req := &tg.MessagesGetCommonChatsRequest{UserID: user, Limit: pageOf(limit)}
	if afterID != "" {
		if _, req.MaxID, err = ParseChatID(afterID); err != nil {
			return nil, err
		}
	}
	res, err := c.API.MessagesGetCommonChats(ctx, req)
	if err != nil {
		return nil, classify(err)
	}
	ents := index(nil, res.GetChats())
	if err := c.remember(ctx, ents); err != nil {
		return nil, err
	}
	out := []engine.Found{}
	for _, cc := range res.GetChats() {
		var p tg.PeerClass
		switch v := cc.(type) {
		case *tg.Chat:
			p = &tg.PeerChat{ChatID: v.ID}
		case *tg.Channel:
			p = &tg.PeerChannel{ChannelID: v.ID}
		default:
			continue
		}
		f, err := c.found(ctx, ents, ents.describe(p))
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// readStates are the answers that say why a message's readers are not told.
var readStates = map[string]string{
	"MESSAGE_NOT_READ_YET":    engine.NotReadYet,
	"USER_PRIVACY_RESTRICTED": engine.ReadHidden,
	"YOUR_PRIVACY_RESTRICTED": engine.ReadHidden,
	"MESSAGE_TOO_OLD":         engine.ReadTooOld,
	"MSG_TOO_OLD":             engine.ReadTooOld,
	"CHAT_TOO_BIG":            engine.ReadTooMany,
	"BROADCAST_FORBIDDEN":     engine.ReadNotShown,
	// The chat is known by now: Telegram means its kind, a channel or a bot.
	"PEER_ID_INVALID": engine.ReadNotShown,
}

// Readers implements engine.Details: messages.getOutboxReadDate for a
// private chat, messages.getMessageReadParticipants for a group.
func (e *Engine) Readers(ctx context.Context, a engine.Account, chat string, msgID int) (engine.Readers, error) {
	c, in, err := e.target(ctx, a, chat)
	if err != nil {
		return engine.Readers{}, err
	}
	out := engine.Readers{State: engine.ReadByOther}
	if _, private := in.(*tg.InputPeerUser); private {
		var res *tg.OutboxReadDate
		if res, err = c.API.MessagesGetOutboxReadDate(ctx, &tg.MessagesGetOutboxReadDateRequest{Peer: in, MsgID: msgID}); err == nil {
			out.ReadAt = at(res.Date)
		}
	} else {
		var list []tg.ReadParticipantDate
		list, err = c.API.MessagesGetMessageReadParticipants(ctx, &tg.MessagesGetMessageReadParticipantsRequest{Peer: in, MsgID: msgID})
		if err == nil && len(list) == 0 {
			out.State = engine.NotReadYet
		}
		for _, r := range list {
			// Telegram names them by ID only; the chat list may know more.
			p := engine.Person{ID: chatID(chats.User, r.UserID), Date: at(r.Date)}
			ch, known, err := c.cachedChat(ctx, chats.User, r.UserID)
			if err != nil {
				return engine.Readers{}, err
			}
			if known {
				p.Name = ch.Title
			}
			out.People = append(out.People, p)
		}
	}
	if err != nil {
		if rpc, ok := tgerr.As(err); ok && readStates[rpc.Type] != "" {
			return engine.Readers{State: readStates[rpc.Type]}, nil
		}
		return engine.Readers{}, classify(err)
	}
	return out, nil
}

// reactionText is an emoji, "custom:ID" for a custom one, or "paid".
func reactionText(r tg.ReactionClass) string {
	switch v := r.(type) {
	case *tg.ReactionEmoji:
		return v.Emoticon
	case *tg.ReactionCustomEmoji:
		return "custom:" + strconv.FormatInt(v.DocumentID, 10)
	case *tg.ReactionPaid:
		return "paid"
	}
	return ""
}

// Reactions implements engine.Details with
// messages.getMessageReactionsList.
func (e *Engine) Reactions(ctx context.Context, a engine.Account, chat string, msgID int, cursor string, limit int) (engine.ReactionPage, error) {
	c, in, err := e.target(ctx, a, chat)
	if err != nil {
		return engine.ReactionPage{}, err
	}
	req := &tg.MessagesGetMessageReactionsListRequest{Peer: in, ID: msgID, Limit: pageOf(limit)}
	if cursor != "" {
		req.SetOffset(cursor)
	}
	res, err := c.API.MessagesGetMessageReactionsList(ctx, req)
	if err != nil {
		return engine.ReactionPage{}, classify(err)
	}
	ents := index(res.Users, res.Chats)
	if err := c.remember(ctx, ents); err != nil {
		return engine.ReactionPage{}, err
	}
	page := engine.ReactionPage{Count: res.Count, Next: res.NextOffset, People: []engine.Person{}}
	for _, r := range res.Reactions {
		kind, id := space(r.PeerID)
		p := engine.Person{ID: chatID(kind, id), Date: at(r.Date), Reaction: reactionText(r.Reaction)}
		if ch := ents.describe(r.PeerID); ch != nil {
			p.Name = ch.Title
		}
		page.People = append(page.People, p)
	}
	return page, nil
}

var errUnseen = errors.New("gotd: unseen is mentions or reactions")

// Unseen implements engine.Details. Neither request marks anything seen.
func (e *Engine) Unseen(ctx context.Context, a engine.Account, chat, what string, limit int) ([]engine.ChatMessage, error) {
	c, in, err := e.target(ctx, a, chat)
	if err != nil {
		return nil, err
	}
	var res tg.MessagesMessagesClass
	switch what {
	case engine.UnseenMentions:
		res, err = c.API.MessagesGetUnreadMentions(ctx, &tg.MessagesGetUnreadMentionsRequest{Peer: in, Limit: pageOf(limit)})
	case engine.UnseenReactions:
		res, err = c.API.MessagesGetUnreadReactions(ctx, &tg.MessagesGetUnreadReactionsRequest{Peer: in, Limit: pageOf(limit)})
	default:
		return nil, errUnseen
	}
	if err != nil {
		return nil, classify(err)
	}
	out, ents := rendered(res)
	return out, c.remember(ctx, ents)
}

// ClearUnseen implements engine.Details. Telegram clears a part at a time
// and says whether there is more.
func (e *Engine) ClearUnseen(ctx context.Context, a engine.Account, chat, what string) error {
	c, in, err := e.target(ctx, a, chat)
	if err != nil {
		return err
	}
	for {
		var res *tg.MessagesAffectedHistory
		switch what {
		case engine.UnseenMentions:
			res, err = c.API.MessagesReadMentions(ctx, &tg.MessagesReadMentionsRequest{Peer: in})
		case engine.UnseenReactions:
			res, err = c.API.MessagesReadReactions(ctx, &tg.MessagesReadReactionsRequest{Peer: in})
		default:
			return errUnseen
		}
		if err != nil {
			return classify(err)
		}
		if res.Offset <= 0 {
			if c.Chats != nil {
				if ns, id, perr := ParseChatID(chat); perr == nil {
					kind := ns
					if ns == "chat" {
						kind = chats.Group
					}
					if err := c.Chats.Repair(ctx, c.UserID, kind, id); err != nil {
						c.logged("updates: the chat list after clearing "+what, err)
					}
				}
			}
			return nil
		}
	}
}

package gotd

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
)

var (
	_ engine.Admin  = (*Engine)(nil)
	_ engine.Copier = (*Engine)(nil)
)

// Copy implements engine.Copier: a forward that drops the author.
func (e *Engine) Copy(ctx context.Context, a engine.Account, fromChat string, ids []int, toChat string, firstID int64) ([]int, error) {
	c, from, err := e.target(ctx, a, fromChat)
	if err != nil {
		return nil, err
	}
	_, to, err := e.target(ctx, a, toChat)
	if err != nil {
		return nil, err
	}
	if err := c.inChat(ctx, from, fromChat, ids...); err != nil {
		return nil, err
	}
	randoms := make([]int64, len(ids))
	for i := range ids {
		randoms[i] = firstID + int64(i)
	}
	res, err := c.API.MessagesForwardMessages(ctx, &tg.MessagesForwardMessagesRequest{FromPeer: from, ID: ids, RandomID: randoms, ToPeer: to, DropAuthor: true})
	if err != nil {
		return nil, sendErr(err)
	}
	return forwarded(res, randoms), nil
}

// person addresses a user the account has met.
func (c *Client) person(ctx context.Context, id string) (*tg.InputUser, error) {
	space, n, err := ParseChatID(id)
	if err != nil || space != "user" {
		return nil, fmt.Errorf("%w: %q is not a person such as user:123", engine.ErrRejected, id)
	}
	in, ok, err := c.chatInput(ctx, chats.User, n)
	if err != nil {
		return nil, notSent("look up "+id, err)
	}
	u, isUser := in.(*tg.InputPeerUser)
	if !ok || !isUser {
		return nil, fmt.Errorf("%w: %s has not been seen by this account yet; read a chat they are in first", engine.ErrRejected, id)
	}
	return &tg.InputUser{UserID: u.UserID, AccessHash: u.AccessHash}, nil
}

// channelOf addresses a supergroup or channel.
func channelOf(in tg.InputPeerClass) (*tg.InputChannel, bool) {
	ch, ok := in.(*tg.InputPeerChannel)
	if !ok {
		return nil, false
	}
	return &tg.InputChannel{ChannelID: ch.ChannelID, AccessHash: ch.AccessHash}, true
}

func randomID() int64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return int64(binary.BigEndian.Uint64(b[:]) >> 1)
}

func unixOr0(t time.Time) int {
	if t.IsZero() {
		return 0
	}
	return int(t.Unix())
}

// Admin implements engine.Admin.
func (e *Engine) Admin(ctx context.Context, a engine.Account, op engine.AdminOp) (engine.AdminResult, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return engine.AdminResult{}, err
	}
	if c.Light {
		// The list of chats and access hashes a light account keeps is too
		// thin for most of these; they are refused rather than half done.
		switch op.Op {
		case "profile_set", "sessions", "session_end", "blocked", "privacy", "privacy_set", "folders", "stickers", "stars", "gifts", "story_post":
		default:
			return engine.AdminResult{}, fmt.Errorf("%w: a light account does not manage chats; give it mode normal", engine.ErrRejected)
		}
	}
	switch op.Op {
	case "contact_add":
		return e.contactAdd(ctx, c, op)
	case "contact_delete", "block", "unblock":
		u, err := c.person(ctx, op.User)
		if err != nil {
			return engine.AdminResult{}, err
		}
		peer := &tg.InputPeerUser{UserID: u.UserID, AccessHash: u.AccessHash}
		switch op.Op {
		case "contact_delete":
			_, err = c.API.ContactsDeleteContacts(ctx, []tg.InputUserClass{u})
		case "block":
			_, err = c.API.ContactsBlock(ctx, &tg.ContactsBlockRequest{ID: peer})
		default:
			_, err = c.API.ContactsUnblock(ctx, &tg.ContactsUnblockRequest{ID: peer})
		}
		return engine.AdminResult{Done: op.Op}, classify(err)
	case "blocked":
		res, err := c.API.ContactsGetBlocked(ctx, &tg.ContactsGetBlockedRequest{Limit: limitOf(op.Limit)})
		if err != nil {
			return engine.AdminResult{}, classify(err)
		}
		var users []tg.UserClass
		var blocked []tg.PeerBlocked
		switch v := res.(type) {
		case *tg.ContactsBlocked:
			users, blocked = v.Users, v.Blocked
		case *tg.ContactsBlockedSlice:
			users, blocked = v.Users, v.Blocked
		}
		ents := index(users, nil)
		out := engine.AdminResult{Done: "listed", Items: []engine.AdminItem{}}
		for _, b := range blocked {
			item := engine.AdminItem{Date: time.Unix(int64(b.Date), 0).UTC()}
			if d := ents.describe(b.PeerID); d != nil {
				item.ID, item.Name, item.Username = chatID(d.Kind, d.PeerID), d.Title, d.Username
			}
			out.Items = append(out.Items, item)
		}
		return out, nil
	case "folders":
		list, err := e.Folders(ctx, a)
		if err != nil {
			return engine.AdminResult{}, err
		}
		out := engine.AdminResult{Done: "listed", Items: []engine.AdminItem{}}
		for _, f := range list {
			out.Items = append(out.Items, engine.AdminItem{ID: strconv.Itoa(f.ID), Name: f.Title, Detail: fmt.Sprintf("%d chats named", len(f.Include))})
		}
		return out, nil
	case "folder_create", "folder_edit":
		return e.folderPut(ctx, c, a, op)
	case "folder_delete":
		_, err := c.API.MessagesUpdateDialogFilter(ctx, &tg.MessagesUpdateDialogFilterRequest{ID: op.FolderID})
		return engine.AdminResult{Done: "deleted", ID: op.FolderID}, classify(err)
	case "group_create":
		return e.groupCreate(ctx, c, op)
	case "profile_set":
		req := &tg.AccountUpdateProfileRequest{}
		if op.FirstName != "" {
			req.SetFirstName(op.FirstName)
		}
		if op.LastName != "" {
			req.SetLastName(op.LastName)
		}
		if op.About != "" {
			req.SetAbout(op.About)
		}
		_, err := c.API.AccountUpdateProfile(ctx, req)
		return engine.AdminResult{Done: "updated"}, classify(err)
	case "stickers":
		res, err := c.API.MessagesGetAllStickers(ctx, 0)
		if err != nil {
			return engine.AdminResult{}, classify(err)
		}
		out := engine.AdminResult{Done: "listed", Items: []engine.AdminItem{}}
		if all, ok := res.(*tg.MessagesAllStickers); ok {
			for _, set := range all.Sets {
				out.Items = append(out.Items, engine.AdminItem{ID: set.ShortName, Name: set.Title, Detail: fmt.Sprintf("%d stickers", set.Count)})
			}
		}
		return out, nil
	case "stars":
		res, err := c.API.PaymentsGetStarsStatus(ctx, &tg.PaymentsGetStarsStatusRequest{Peer: &tg.InputPeerSelf{}})
		if err != nil {
			return engine.AdminResult{}, classify(err)
		}
		balance := int64(0)
		if b, ok := res.Balance.(*tg.StarsAmount); ok {
			balance = b.Amount
		}
		return engine.AdminResult{Done: "listed", Items: []engine.AdminItem{{ID: "balance", Detail: fmt.Sprintf("%d stars", balance)}}}, nil
	case "gifts":
		res, err := c.API.PaymentsGetSavedStarGifts(ctx, &tg.PaymentsGetSavedStarGiftsRequest{Peer: &tg.InputPeerSelf{}, Limit: limitOf(op.Limit)})
		if err != nil {
			return engine.AdminResult{}, classify(err)
		}
		ents := index(res.Users, res.Chats)
		out := engine.AdminResult{Done: "listed", Items: []engine.AdminItem{}}
		for _, g := range res.Gifts {
			item := engine.AdminItem{Date: time.Unix(int64(g.Date), 0).UTC(), Detail: g.Message.Text}
			if g.ConvertStars > 0 {
				item.Role = fmt.Sprintf("worth %d stars", g.ConvertStars)
			}
			if g.FromID != nil {
				if d := ents.describe(g.FromID); d != nil {
					item.ID, item.Name = chatID(d.Kind, d.PeerID), d.Title
				}
			}
			out.Items = append(out.Items, item)
		}
		return out, nil
	case "story_post":
		return e.storyPost(ctx, c, op)
	case "privacy":
		return e.privacyList(ctx, c, op)
	case "privacy_set":
		return e.privacySet(ctx, c, op)
	case "session_end":
		hash, err := strconv.ParseInt(op.Session, 10, 64)
		if err != nil || hash == 0 {
			return engine.AdminResult{}, fmt.Errorf("%w: session is an id from sessions", engine.ErrRejected)
		}
		res, err := c.API.AccountGetAuthorizations(ctx)
		if err != nil {
			return engine.AdminResult{}, classify(err)
		}
		for _, s := range res.Authorizations {
			if s.Hash == hash && s.Current {
				return engine.AdminResult{}, fmt.Errorf("%w: that is the session Gramux runs on; end it from another device", engine.ErrRejected)
			}
		}
		_, err = c.API.AccountResetAuthorization(ctx, hash)
		return engine.AdminResult{Done: "ended"}, classify(err)
	case "sessions":
		res, err := c.API.AccountGetAuthorizations(ctx)
		if err != nil {
			return engine.AdminResult{}, classify(err)
		}
		out := engine.AdminResult{Done: "listed", Items: []engine.AdminItem{}}
		for _, s := range res.Authorizations {
			role := "other"
			if s.Current {
				role = "this one"
			}
			out.Items = append(out.Items, engine.AdminItem{ID: strconv.FormatInt(s.Hash, 10), Name: s.AppName + " " + s.AppVersion, Detail: s.DeviceModel + ", " + s.Platform + ", " + s.Country,
				Role: role, Date: time.Unix(int64(s.DateActive), 0).UTC()})
		}
		return out, nil
	}
	// The rest act on one chat.
	_, in, err := e.target(ctx, a, op.Chat)
	if err != nil {
		return engine.AdminResult{}, notSent("look up "+op.Chat, err)
	}
	return e.chatAdmin(ctx, c, in, op)
}

func limitOf(n int) int {
	if n <= 0 || n > 200 {
		return 100
	}
	return n
}

func (e *Engine) contactAdd(ctx context.Context, c *Client, op engine.AdminOp) (engine.AdminResult, error) {
	if op.Phone != "" {
		res, err := c.API.ContactsImportContacts(ctx, []tg.InputPhoneContact{{ClientID: randomID(), Phone: op.Phone, FirstName: op.FirstName, LastName: op.LastName}})
		if err != nil {
			return engine.AdminResult{}, classify(err)
		}
		if len(res.Imported) == 0 {
			return engine.AdminResult{}, fmt.Errorf("%w: no Telegram account has that phone number, or it hides it", engine.ErrNotFound)
		}
		c.logged("contact_add: remembering the person", c.remember(ctx, index(res.Users, nil)))
		return engine.AdminResult{Done: "added", Chat: chatID(chats.User, res.Imported[0].UserID)}, nil
	}
	u, err := c.person(ctx, op.User)
	if err != nil {
		return engine.AdminResult{}, err
	}
	_, err = c.API.ContactsAddContact(ctx, &tg.ContactsAddContactRequest{ID: u, FirstName: op.FirstName, LastName: op.LastName})
	return engine.AdminResult{Done: "added", Chat: op.User}, classify(err)
}

func (e *Engine) folderPut(ctx context.Context, c *Client, a engine.Account, op engine.AdminOp) (engine.AdminResult, error) {
	id := op.FolderID
	var current *tg.DialogFilter
	res, err := c.API.MessagesGetDialogFilters(ctx)
	if err != nil {
		return engine.AdminResult{}, notSent("read the folders", err)
	}
	used := map[int]bool{}
	for _, f := range res.Filters {
		if any, ok := f.(interface{ GetID() int }); ok { // a shared folder, too
			used[any.GetID()] = true
		}
		if df, ok := f.(*tg.DialogFilter); ok && df.ID == id {
			current = df
		}
	}
	if op.Op == "folder_edit" && current == nil {
		return engine.AdminResult{}, fmt.Errorf("%w: there is no folder %d", engine.ErrNotFound, id)
	}
	if op.Op == "folder_create" {
		// Folder ids start at 2; 0 and 1 are the main list and the archive.
		for id = 2; used[id]; id++ {
		}
		current = &tg.DialogFilter{ID: id}
	}
	if op.Title != "" {
		current.Title = tg.TextWithEntities{Text: op.Title}
	}
	if len(op.Chats) > 0 {
		current.IncludePeers = nil
		for _, ch := range op.Chats {
			_, in, err := e.target(ctx, a, ch)
			if err != nil {
				return engine.AdminResult{}, notSent("look up "+ch, err)
			}
			current.IncludePeers = append(current.IncludePeers, in)
		}
		// A pinned chat is in the folder, also if it is not on the other list.
		asked := c.peerIDs(current.IncludePeers)
		current.PinnedPeers = slices.DeleteFunc(current.PinnedPeers, func(p tg.InputPeerClass) bool {
			id := c.peerIDs([]tg.InputPeerClass{p})
			return len(id) == 0 || !slices.Contains(asked, id[0])
		})
	}
	if current.Title.Text == "" {
		return engine.AdminResult{}, fmt.Errorf("%w: a folder needs a title", engine.ErrRejected)
	}
	req := &tg.MessagesUpdateDialogFilterRequest{ID: id}
	req.SetFilter(current)
	_, err = c.API.MessagesUpdateDialogFilter(ctx, req)
	return engine.AdminResult{Done: "saved", ID: id}, classify(err)
}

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
			if _, err := c.API.ChannelsEditBanned(ctx, &tg.ChannelsEditBannedRequest{Channel: channel, Participant: peer, BannedRights: tg.ChatBannedRights{}}); err != nil {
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

// ownBan looks at a person in a channel: whether a ban by the account itself
// stands, and if not whether they are in.
func (c *Client) ownBan(ctx context.Context, ch *tg.InputChannel, u *tg.InputUser) (stands, in bool, err error) {
	res, err := c.API.ChannelsGetParticipant(ctx, &tg.ChannelsGetParticipantRequest{Channel: ch, Participant: &tg.InputPeerUser{UserID: u.UserID, AccessHash: u.AccessHash}})
	if tgerr.Is(err, "USER_NOT_PARTICIPANT") {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	switch p := res.Participant.(type) {
	case *tg.ChannelParticipantBanned:
		out := p.BannedRights.ViewMessages
		return out && p.KickedBy == c.UserID, !out && !p.Left, nil
	case *tg.ChannelParticipantLeft:
		return false, false, nil
	}
	return false, true, nil
}

// privacyKeys are the settings privacy reads and changes, by name.
var privacyKeys = map[string]func() tg.InputPrivacyKeyClass{
	"last_seen":      func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyStatusTimestamp{} },
	"phone_number":   func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyPhoneNumber{} },
	"profile_photo":  func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyProfilePhoto{} },
	"bio":            func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyAbout{} },
	"forwards":       func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyForwards{} },
	"calls":          func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyPhoneCall{} },
	"groups":         func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyChatInvite{} },
	"voice_messages": func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyVoiceMessages{} },
	"birthday":       func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyBirthday{} },
	"find_by_phone":  func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyAddedByPhone{} },
}

// PrivacyKeys are the names of the settings privacy handles.
func PrivacyKeys() []string {
	out := make([]string, 0, len(privacyKeys))
	for k := range privacyKeys {
		out = append(out, k)
	}
	return out
}

// privacyRules is a setting taken apart: its base, its exceptions, and
// what Gramux does not change, kept as it is.
type privacyRules struct {
	base                  string // everybody, contacts, nobody
	allowUsers, denyUsers []int64
	allowChats, denyChats []int64
	kept                  []tg.PrivacyRuleClass
}

func parseRules(rules []tg.PrivacyRuleClass) privacyRules {
	p := privacyRules{base: "nobody"}
	for _, r := range rules {
		switch v := r.(type) {
		case *tg.PrivacyValueAllowAll:
			p.base = "everybody"
		case *tg.PrivacyValueAllowContacts:
			p.base = "contacts"
		case *tg.PrivacyValueDisallowAll:
			p.base = "nobody"
		case *tg.PrivacyValueAllowUsers:
			p.allowUsers = append(p.allowUsers, v.Users...)
		case *tg.PrivacyValueDisallowUsers:
			p.denyUsers = append(p.denyUsers, v.Users...)
		case *tg.PrivacyValueAllowChatParticipants:
			p.allowChats = append(p.allowChats, v.Chats...)
		case *tg.PrivacyValueDisallowChatParticipants:
			p.denyChats = append(p.denyChats, v.Chats...)
		default:
			p.kept = append(p.kept, r)
		}
	}
	return p
}

func (e *Engine) privacyList(ctx context.Context, c *Client, op engine.AdminOp) (engine.AdminResult, error) {
	keys := PrivacyKeys()
	if op.Key != "" {
		keys = []string{op.Key}
	}
	out := engine.AdminResult{Done: "listed", Items: []engine.AdminItem{}}
	for _, k := range keys {
		mk, ok := privacyKeys[k]
		if !ok {
			return engine.AdminResult{}, fmt.Errorf("%w: no privacy setting %q", engine.ErrRejected, k)
		}
		res, err := c.API.AccountGetPrivacy(ctx, mk())
		if err != nil {
			return engine.AdminResult{}, classify(err)
		}
		_ = c.remember(ctx, index(res.Users, res.Chats))
		p := parseRules(res.Rules)
		detail := fmt.Sprintf("allowed: %d people, %d groups; not allowed: %d people, %d groups", len(p.allowUsers), len(p.allowChats), len(p.denyUsers), len(p.denyChats))
		if len(p.kept) > 0 {
			detail += fmt.Sprintf("; %d other rules", len(p.kept))
		}
		out.Items = append(out.Items, engine.AdminItem{ID: k, Role: p.base, Detail: detail})
	}
	return out, nil
}

// privacySet changes a setting as a diff: what the call names changes,
// every other rule stays.
func (e *Engine) privacySet(ctx context.Context, c *Client, op engine.AdminOp) (engine.AdminResult, error) {
	mk, ok := privacyKeys[op.Key]
	if !ok {
		return engine.AdminResult{}, fmt.Errorf("%w: no privacy setting %q", engine.ErrRejected, op.Key)
	}
	res, err := c.API.AccountGetPrivacy(ctx, mk())
	if err != nil {
		return engine.AdminResult{}, classify(err)
	}
	if err := c.remember(ctx, index(res.Users, res.Chats)); err != nil {
		return engine.AdminResult{}, err
	}
	p, err := applyPrivacy(parseRules(res.Rules), op)
	if err != nil {
		return engine.AdminResult{}, err
	}
	users := func(ids []int64) ([]tg.InputUserClass, error) {
		var out []tg.InputUserClass
		for _, id := range ids {
			u, err := c.person(ctx, chatID(chats.User, id))
			if err != nil {
				return nil, err
			}
			out = append(out, u)
		}
		return out, nil
	}
	var rules []tg.InputPrivacyRuleClass
	if len(p.allowUsers) > 0 {
		in, err := users(p.allowUsers)
		if err != nil {
			return engine.AdminResult{}, err
		}
		rules = append(rules, &tg.InputPrivacyValueAllowUsers{Users: in})
	}
	if len(p.denyUsers) > 0 {
		in, err := users(p.denyUsers)
		if err != nil {
			return engine.AdminResult{}, err
		}
		rules = append(rules, &tg.InputPrivacyValueDisallowUsers{Users: in})
	}
	if len(p.allowChats) > 0 {
		rules = append(rules, &tg.InputPrivacyValueAllowChatParticipants{Chats: p.allowChats})
	}
	if len(p.denyChats) > 0 {
		rules = append(rules, &tg.InputPrivacyValueDisallowChatParticipants{Chats: p.denyChats})
	}
	for _, r := range p.kept {
		switch r.(type) {
		case *tg.PrivacyValueAllowCloseFriends:
			rules = append(rules, &tg.InputPrivacyValueAllowCloseFriends{})
		case *tg.PrivacyValueAllowPremium:
			rules = append(rules, &tg.InputPrivacyValueAllowPremium{})
		case *tg.PrivacyValueAllowBots:
			rules = append(rules, &tg.InputPrivacyValueAllowBots{})
		case *tg.PrivacyValueDisallowBots:
			rules = append(rules, &tg.InputPrivacyValueDisallowBots{})
		case *tg.PrivacyValueDisallowContacts:
			rules = append(rules, &tg.InputPrivacyValueDisallowContacts{})
		}
	}
	switch p.base {
	case "everybody":
		rules = append(rules, &tg.InputPrivacyValueAllowAll{})
	case "contacts":
		rules = append(rules, &tg.InputPrivacyValueAllowContacts{})
	case "nobody":
		rules = append(rules, &tg.InputPrivacyValueDisallowAll{})
	default:
		return engine.AdminResult{}, fmt.Errorf("%w: value is everybody, contacts or nobody", engine.ErrRejected)
	}
	_, err = c.API.AccountSetPrivacy(ctx, &tg.AccountSetPrivacyRequest{Key: mk(), Rules: rules})
	return engine.AdminResult{Done: "set"}, classify(err)
}

// applyPrivacy changes a setting as an operation says: its base when Value
// is set, and only the exceptions it names.
func applyPrivacy(p privacyRules, op engine.AdminOp) (privacyRules, error) {
	if op.Value != "" {
		p.base = op.Value
	}
	drop := func(list []int64, id int64) []int64 {
		out := list[:0:0]
		for _, v := range list {
			if v != id {
				out = append(out, v)
			}
		}
		return out
	}
	apply := func(ids []string, allow, clear bool) error {
		for _, id := range ids {
			space, n, err := ParseChatID(id)
			if err != nil {
				return fmt.Errorf("%w: %q is not a chat id", engine.ErrRejected, id)
			}
			if space == "user" {
				p.allowUsers, p.denyUsers = drop(p.allowUsers, n), drop(p.denyUsers, n)
				if !clear && allow {
					p.allowUsers = append(p.allowUsers, n)
				} else if !clear {
					p.denyUsers = append(p.denyUsers, n)
				}
				continue
			}
			p.allowChats, p.denyChats = drop(p.allowChats, n), drop(p.denyChats, n)
			if !clear && allow {
				p.allowChats = append(p.allowChats, n)
			} else if !clear {
				p.denyChats = append(p.denyChats, n)
			}
		}
		return nil
	}
	if err := apply(op.Allow, true, false); err != nil {
		return p, err
	}
	if err := apply(op.Disallow, false, false); err != nil {
		return p, err
	}
	if err := apply(op.Clear, false, true); err != nil {
		return p, err
	}
	return p, nil
}

// storyPost posts a photo or video story of the account's own, seen by
// those op.Value says: everybody, contacts (the default) or close_friends.
func (e *Engine) storyPost(ctx context.Context, c *Client, op engine.AdminOp) (engine.AdminResult, error) {
	if op.File == nil {
		return engine.AdminResult{}, fmt.Errorf("%w: a story needs its photo or video", engine.ErrRejected)
	}
	body, err := op.File.Open()
	if err != nil {
		return engine.AdminResult{}, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	defer func() { _ = body.Close() }()
	file, err := uploader.NewUploader(c.API).Upload(ctx, uploader.NewUpload(op.File.Name, body, op.File.Size))
	if err != nil {
		return engine.AdminResult{}, notSent("upload", err)
	}
	var media tg.InputMediaClass = &tg.InputMediaUploadedPhoto{File: file}
	if strings.HasPrefix(op.File.MimeType, "video/") {
		media = &tg.InputMediaUploadedDocument{File: file, MimeType: op.File.MimeType,
			Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeVideo{SupportsStreaming: true}}}
	}
	var who tg.InputPrivacyRuleClass = &tg.InputPrivacyValueAllowContacts{}
	switch op.Value {
	case "everybody":
		who = &tg.InputPrivacyValueAllowAll{}
	case "close_friends":
		who = &tg.InputPrivacyValueAllowCloseFriends{}
	}
	req := &tg.StoriesSendStoryRequest{Peer: &tg.InputPeerSelf{}, Media: media, PrivacyRules: []tg.InputPrivacyRuleClass{who}, RandomID: randomID()}
	if op.Title != "" {
		req.SetCaption(op.Title)
	}
	if _, err := c.API.StoriesSendStory(ctx, req); err != nil {
		return engine.AdminResult{}, sendErr(err)
	}
	return engine.AdminResult{Done: "posted"}, nil
}

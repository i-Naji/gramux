package gotd

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"strconv"
	"time"

	"github.com/gotd/td/tg"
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

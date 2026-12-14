package gotd

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
)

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

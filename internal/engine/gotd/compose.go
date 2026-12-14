package gotd

import (
	"context"
	"fmt"

	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/engine"
)

var (
	_ engine.Composer = (*Engine)(nil)
	_ engine.Polls    = (*Engine)(nil)
	_ engine.Inline   = (*Engine)(nil)
	_ engine.Language = (*Engine)(nil)
)

func cardMedia(card engine.Card) tg.InputMediaClass {
	switch {
	case card.Place != nil:
		p := card.Place
		point := &tg.InputGeoPoint{Lat: p.Lat, Long: p.Long}
		if p.Title == "" {
			return &tg.InputMediaGeoPoint{GeoPoint: point}
		}
		return &tg.InputMediaVenue{GeoPoint: point, Title: p.Title, Address: p.Address}
	case card.Contact != nil:
		return &tg.InputMediaContact{PhoneNumber: card.Contact.Phone, FirstName: card.Contact.FirstName, LastName: card.Contact.LastName}
	case card.Dice != "":
		return &tg.InputMediaDice{Emoticon: card.Dice}
	}
	return nil
}

// SendCard implements engine.Composer with messages.sendMedia.
func (e *Engine) SendCard(ctx context.Context, a engine.Account, chatID string, id int64, card engine.Card, o engine.SendOptions) (msgID, value int, err error) {
	media := cardMedia(card)
	if media == nil {
		return 0, 0, fmt.Errorf("%w: the card is empty", engine.ErrNotSent)
	}
	c, in, err := e.sendTarget(ctx, a, chatID)
	if err != nil {
		return 0, 0, err
	}
	req := &tg.MessagesSendMediaRequest{Peer: in, Media: media, RandomID: id}
	schedule(req, o)
	res, err := c.API.MessagesSendMedia(ctx, req)
	if err != nil {
		return 0, 0, sendErr(err)
	}
	msgID, err = sent(res, id)
	return msgID, thrown(res), err
}

// thrown is the value of the dice a reply carries, 0 without any.
func thrown(res tg.UpdatesClass) int {
	u, ok := res.(*tg.Updates)
	if !ok {
		return 0
	}
	for _, up := range u.Updates {
		var mc tg.MessageClass
		switch v := up.(type) {
		case *tg.UpdateNewMessage:
			mc = v.Message
		case *tg.UpdateNewChannelMessage:
			mc = v.Message
		}
		if m, ok := mc.(*tg.Message); ok {
			if d, ok := m.Media.(*tg.MessageMediaDice); ok {
				return d.Value
			}
		}
	}
	return 0
}

// ShowDoing implements engine.Composer with messages.setTyping.
func (e *Engine) ShowDoing(ctx context.Context, a engine.Account, chatID, what string) error {
	var action tg.SendMessageActionClass
	switch what {
	case engine.Typing:
		action = &tg.SendMessageTypingAction{}
	case engine.RecordingVoice:
		action = &tg.SendMessageRecordAudioAction{}
	case engine.SendingFile:
		action = &tg.SendMessageUploadDocumentAction{}
	case engine.DoingNothing:
		action = &tg.SendMessageCancelAction{}
	default:
		return fmt.Errorf("gotd: no action is called %q", what)
	}
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return err
	}
	_, err = c.API.MessagesSetTyping(ctx, &tg.MessagesSetTypingRequest{Peer: in, Action: action})
	return classify(err)
}

// UnpinAll implements engine.Composer. Telegram unpins a part at a time and
// says whether there is more.
func (e *Engine) UnpinAll(ctx context.Context, a engine.Account, chatID string) error {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return err
	}
	for {
		res, err := c.API.MessagesUnpinAllMessages(ctx, &tg.MessagesUnpinAllMessagesRequest{Peer: in})
		if err != nil {
			return classify(err)
		}
		if res.Offset <= 0 {
			return nil
		}
	}
}

// LinkPreview implements engine.Language with messages.getWebPagePreview.
func (e *Engine) LinkPreview(ctx context.Context, a engine.Account, url string) (engine.LinkPreview, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return engine.LinkPreview{}, err
	}
	res, err := c.API.MessagesGetWebPagePreview(ctx, &tg.MessagesGetWebPagePreviewRequest{Message: url})
	if err != nil {
		return engine.LinkPreview{}, classify(err)
	}
	if media, ok := res.Media.(*tg.MessageMediaWebPage); ok {
		switch p := media.Webpage.(type) {
		case *tg.WebPage:
			return engine.LinkPreview{URL: p.URL, Site: p.SiteName, Type: p.Type, Title: p.Title, Description: p.Description, Author: p.Author}, nil
		case *tg.WebPagePending:
			return engine.LinkPreview{URL: url, Pending: true}, nil
		}
	}
	return engine.LinkPreview{URL: url, None: true}, nil
}

// Translate implements engine.Language with messages.translateText.
func (e *Engine) Translate(ctx context.Context, a engine.Account, chatID string, msgIDs []int, to string) ([]string, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return nil, err
	}
	if err := c.inChat(ctx, in, chatID, msgIDs...); err != nil {
		return nil, err
	}
	req := &tg.MessagesTranslateTextRequest{ToLang: to}
	req.SetPeer(in)
	req.SetID(msgIDs)
	res, err := c.API.MessagesTranslateText(ctx, req)
	if err != nil {
		return nil, classify(err)
	}
	out := make([]string, 0, len(res.Result))
	for _, t := range res.Result {
		out = append(out, t.Text)
	}
	return out, nil
}

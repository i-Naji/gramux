package gotd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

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

// Scheduled implements engine.Composer with messages.getScheduledHistory.
func (e *Engine) Scheduled(ctx context.Context, a engine.Account, chatID string) ([]engine.ChatMessage, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return nil, err
	}
	res, err := c.API.MessagesGetScheduledHistory(ctx, &tg.MessagesGetScheduledHistoryRequest{Peer: in})
	if err != nil {
		return nil, classify(err)
	}
	out, _ := rendered(res)
	slices.SortStableFunc(out, func(a, b engine.ChatMessage) int { return a.Date.Compare(b.Date) })
	return out, nil
}

// SendScheduled implements engine.Composer.
func (e *Engine) SendScheduled(ctx context.Context, a engine.Account, chatID string, ids []int) ([]int, error) {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return nil, err
	}
	res, err := c.API.MessagesSendScheduledMessages(ctx, &tg.MessagesSendScheduledMessagesRequest{Peer: in, ID: ids})
	if err != nil {
		return nil, classify(err)
	}
	var sent []int
	if u, ok := res.(*tg.Updates); ok {
		for _, up := range u.Updates {
			if gone, ok := up.(*tg.UpdateDeleteScheduledMessages); ok {
				sent = append(sent, gone.SentMessages...)
			}
		}
	}
	return sent, nil
}

// DropScheduled implements engine.Composer.
func (e *Engine) DropScheduled(ctx context.Context, a engine.Account, chatID string, ids []int) error {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return err
	}
	_, err = c.API.MessagesDeleteScheduledMessages(ctx, &tg.MessagesDeleteScheduledMessagesRequest{Peer: in, ID: ids})
	return classify(err)
}

// Drafts implements engine.Composer with messages.getAllDrafts, which
// answers with one update for each.
func (e *Engine) Drafts(ctx context.Context, a engine.Account) ([]engine.Draft, error) {
	c, err := e.client(ctx, a)
	if err != nil {
		return nil, err
	}
	res, err := c.API.MessagesGetAllDrafts(ctx)
	if err != nil {
		return nil, classify(err)
	}
	out := []engine.Draft{}
	u, ok := res.(*tg.Updates)
	if !ok {
		return out, nil
	}
	ents := index(u.Users, u.Chats)
	if err := c.remember(ctx, ents); err != nil {
		return nil, err
	}
	for _, up := range u.Updates {
		v, ok := up.(*tg.UpdateDraftMessage)
		if !ok {
			continue
		}
		m, ok := v.Draft.(*tg.DraftMessage)
		if !ok {
			continue // none any more
		}
		kind, id := space(v.Peer)
		d := engine.Draft{Chat: chatID(kind, id), Text: m.Message, Date: at(m.Date)}
		if ch := ents.describe(v.Peer); ch != nil {
			d.Title = ch.Title
		}
		if r, ok := m.ReplyTo.(*tg.InputReplyToMessage); ok {
			d.ReplyTo = r.ReplyToMsgID
		}
		out = append(out, d)
	}
	return out, nil
}

// SaveDraft implements engine.Composer with messages.saveDraft.
func (e *Engine) SaveDraft(ctx context.Context, a engine.Account, chatID, text string, replyTo int) error {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return err
	}
	req := &tg.MessagesSaveDraftRequest{Peer: in, Message: text}
	if replyTo > 0 {
		req.SetReplyTo(&tg.InputReplyToMessage{ReplyToMsgID: replyTo})
	}
	if _, err = c.API.MessagesSaveDraft(ctx, req); tgerr.Is(err, "MESSAGE_NOT_MODIFIED") {
		err = nil
	}
	return classify(err)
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

// pollIn fetches the poll a message carries.
func (c *Client) pollIn(ctx context.Context, chat string, msgID int) (*tg.MessageMediaPoll, error) {
	ns, id, err := ParseChatID(chat)
	if err != nil {
		return nil, err
	}
	m, err := c.chatMessage(ctx, ns, id, msgID)
	if err != nil {
		return nil, err
	}
	media, ok := m.Media.(*tg.MessageMediaPoll)
	if !ok {
		return nil, fmt.Errorf("%w: message %d carries no poll", engine.ErrRejected, msgID)
	}
	return media, nil
}

// ClosePoll implements engine.Polls: the message is edited to carry the
// same poll, closed.
func (e *Engine) ClosePoll(ctx context.Context, a engine.Account, chatID string, msgID int) error {
	c, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return err
	}
	media, err := c.pollIn(ctx, chatID, msgID)
	if err != nil {
		return err
	}
	poll := media.Poll
	poll.Closed = true
	req := &tg.MessagesEditMessageRequest{Peer: in, ID: msgID}
	req.SetMedia(&tg.InputMediaPoll{Poll: poll})
	if _, err = c.API.MessagesEditMessage(ctx, req); tgerr.Is(err, "MESSAGE_NOT_MODIFIED") {
		err = nil // closed already
	}
	return classify(err)
}

// maxBallots is Telegram's largest page of votes.
const maxBallots = 50

// Ballots implements engine.Polls with messages.getPollVotes.
func (e *Engine) Ballots(ctx context.Context, a engine.Account, chat string, msgID int, cursor string, limit int) (engine.BallotPage, error) {
	c, in, err := e.target(ctx, a, chat)
	if err != nil {
		return engine.BallotPage{}, err
	}
	media, err := c.pollIn(ctx, chat, msgID)
	if err != nil {
		return engine.BallotPage{}, err
	}
	place := map[string]int{}
	for i, ac := range media.Poll.Answers {
		if answer, ok := ac.(*tg.PollAnswer); ok {
			place[string(answer.Option)] = i
		}
	}
	req := &tg.MessagesGetPollVotesRequest{Peer: in, ID: msgID, Limit: min(pageOf(limit), maxBallots)}
	if cursor != "" {
		req.SetOffset(cursor)
	}
	res, err := c.API.MessagesGetPollVotes(ctx, req)
	if err != nil {
		return engine.BallotPage{}, classify(err)
	}
	ents := index(res.Users, res.Chats)
	if err := c.remember(ctx, ents); err != nil {
		return engine.BallotPage{}, err
	}
	page := engine.BallotPage{Count: res.Count, Next: res.NextOffset, Ballots: []engine.Ballot{}}
	for _, vc := range res.Votes {
		var chosen [][]byte
		switch v := vc.(type) {
		case *tg.MessagePeerVote:
			chosen = [][]byte{v.Option}
		case *tg.MessagePeerVoteMultiple:
			chosen = v.Options
		}
		kind, id := space(vc.GetPeer())
		b := engine.Ballot{ID: chatID(kind, id), Date: at(vc.GetDate()), Options: []int{}}
		if ch := ents.describe(vc.GetPeer()); ch != nil {
			b.Name = ch.Title
		}
		for _, o := range chosen {
			if i, ok := place[string(o)]; ok {
				b.Options = append(b.Options, i)
			}
		}
		page.Ballots = append(page.Ballots, b)
	}
	return page, nil
}

// offers asks a bot for its results to a query in a chat. Asked twice the
// bot may count twice, so the request is not repeated.
func (e *Engine) offers(ctx context.Context, a engine.Account, in tg.InputPeerClass, bot, query, cursor string) (*Client, *tg.MessagesBotResults, error) {
	c, b, _, err := e.botPeer(ctx, a, bot)
	if err != nil {
		return nil, nil, err
	}
	res, err := c.API.MessagesGetInlineBotResults(once(ctx), &tg.MessagesGetInlineBotResultsRequest{
		Bot: &tg.InputUser{UserID: b.ID, AccessHash: b.AccessHash}, Peer: in, Query: query, Offset: cursor,
	})
	return c, res, classify(err)
}

func inlineResult(rc tg.BotInlineResultClass) engine.InlineResult {
	out := engine.InlineResult{ID: rc.GetID(), Type: rc.GetType()}
	out.Title, _ = rc.GetTitle()
	out.Description, _ = rc.GetDescription()
	if v, ok := rc.(*tg.BotInlineResult); ok {
		out.URL = v.URL
	}
	out.Digest = digestOf(rc, out)
	msg := rc.GetSendMessage()
	if m, ok := msg.(interface{ GetMessage() string }); ok {
		out.Text = m.GetMessage()
	}
	if m, ok := msg.(interface {
		GetEntities() ([]tg.MessageEntityClass, bool)
	}); ok {
		ents, _ := m.GetEntities()
		out.Links = linksOf(out.Text, ents)
	}
	if m, ok := msg.(interface {
		GetReplyMarkup() (tg.ReplyMarkupClass, bool)
	}); ok {
		markup, _ := m.GetReplyMarkup()
		out.Buttons = chatMessage(&tg.Message{ReplyMarkup: markup}).Buttons
	}
	return out
}

// digestOf stands for what a result would send: its words, buttons and links,
// and which photo or file it carries. References that Telegram renews between
// two queries are left out.
func digestOf(rc tg.BotInlineResultClass, shown engine.InlineResult) string {
	sum := sha256.New()
	enc := json.NewEncoder(sum)
	_ = enc.Encode(shown)
	_ = enc.Encode(rc.GetSendMessage())
	switch v := rc.(type) {
	case *tg.BotInlineResult:
		_ = enc.Encode([]any{v.URL, v.Thumb, v.Content})
	case *tg.BotInlineMediaResult:
		if p, ok := v.Photo.(*tg.Photo); ok {
			_ = enc.Encode(p.ID)
		}
		if d, ok := v.Document.(*tg.Document); ok {
			_ = enc.Encode(d.ID)
		}
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// InlineQuery implements engine.Inline with messages.getInlineBotResults.
func (e *Engine) InlineQuery(ctx context.Context, a engine.Account, chatID, bot, query, cursor string) (engine.InlinePage, error) {
	_, in, err := e.target(ctx, a, chatID)
	if err != nil {
		return engine.InlinePage{}, err
	}
	_, res, err := e.offers(ctx, a, in, bot, query, cursor)
	if err != nil {
		return engine.InlinePage{}, err
	}
	page := engine.InlinePage{Next: res.NextOffset, Results: []engine.InlineResult{}}
	for _, rc := range res.Results {
		page.Results = append(page.Results, inlineResult(rc))
	}
	return page, nil
}

// SendInline implements engine.Inline with messages.sendInlineBotResult.
func (e *Engine) SendInline(ctx context.Context, a engine.Account, chatID string, id int64, bot, query, resultID, title, digest string, o engine.SendOptions) (int, error) {
	_, in, err := e.sendTarget(ctx, a, chatID)
	if err != nil {
		return 0, err
	}
	c, res, err := e.offers(ctx, a, in, bot, query, "")
	if err != nil {
		return 0, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	offered := slices.ContainsFunc(res.Results, func(rc tg.BotInlineResultClass) bool {
		r := inlineResult(rc)
		return r.ID == resultID && r.Title == title && (digest == "" || digest == r.Digest)
	})
	if !offered {
		return 0, fmt.Errorf("%w: %s no longer offers the result %q titled %q", engine.ErrNotSent, bot, resultID, title)
	}
	req := &tg.MessagesSendInlineBotResultRequest{Peer: in, RandomID: id, QueryID: res.QueryID, ID: resultID}
	schedule(req, o)
	out, err := c.API.MessagesSendInlineBotResult(ctx, req)
	if err != nil {
		return 0, sendErr(err)
	}
	return sent(out, id)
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

// plain is text of a table, which may not be nil.
func plain(text string) tg.RichTextClass {
	if text == "" {
		return &tg.TextEmpty{}
	}
	return &tg.TextPlain{Text: text}
}

var number = regexp.MustCompile(`^[-+]?[0-9][0-9,.]*%?$`)

func table(t engine.Table) *tg.PageBlockTable {
	right := make([]bool, len(t.Columns))
	for i := range right {
		right[i] = !slices.ContainsFunc(t.Rows, func(r []string) bool { return r[i] != "" && !number.MatchString(r[i]) })
	}
	row := func(cells []string, head bool) tg.PageTableRow {
		var out tg.PageTableRow
		for i, text := range cells {
			cell := tg.PageTableCell{Header: head, AlignRight: right[i]}
			cell.SetText(plain(text))
			if rest, ok := strings.CutPrefix(text, "https://"); ok && !strings.ContainsAny(text, " \n") {
				cell.SetText(&tg.TextURL{Text: plain(rest), URL: text})
			}
			out.Cells = append(out.Cells, cell)
		}
		return out
	}
	out := &tg.PageBlockTable{Bordered: true, Striped: true, Title: plain(t.Title), Rows: []tg.PageTableRow{row(t.Columns, true)}}
	for _, r := range t.Rows {
		out.Rows = append(out.Rows, row(r, false))
	}
	return out
}

// SendTables implements engine.Composer with a rich message. Telegram takes
// Markdown and HTML for one from bots only; an account sends blocks.
func (e *Engine) SendTables(ctx context.Context, a engine.Account, chatID string, id int64, tables []engine.Table, o engine.SendOptions) (int, error) {
	c, in, err := e.sendTarget(ctx, a, chatID)
	if err != nil {
		return 0, err
	}
	rich := &tg.InputRichMessage{}
	for _, t := range tables {
		rich.Blocks = append(rich.Blocks, table(t))
	}
	req := &tg.MessagesSendMessageRequest{Peer: in, RandomID: id}
	req.SetRichMessage(rich)
	schedule(req, o)
	res, err := c.API.MessagesSendMessage(ctx, req)
	if err != nil {
		return 0, sendErr(err)
	}
	return sent(res, id)
}

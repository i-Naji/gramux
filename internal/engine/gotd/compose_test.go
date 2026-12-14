package gotd_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
)

// delivers is the answer to a send that made message msgID.
func delivers(random int64, msgID int, more ...tg.UpdateClass) *tg.Updates {
	return &tg.Updates{Updates: append([]tg.UpdateClass{&tg.UpdateMessageID{ID: msgID, RandomID: random}}, more...), Date: 1}
}

var tomorrow = time.Unix(90000, 0).UTC()

// Every kind of send can be left for later. Telegram answers with the
// scheduled message's own number.
func TestSendsAreScheduled(t *testing.T) {
	l, srv := listedLane(t)
	due := 0
	script.Answer(srv, func(req *tg.MessagesSendMessageRequest) (*tg.Updates, error) {
		due, _ = req.GetScheduleDate()
		return delivers(req.RandomID, 3), nil
	})
	if id, err := l.Engine.SendTo(ctx, t1, "user:502", 40, "good morning", engine.SendOptions{At: tomorrow}); err != nil || id != 3 || due != 90000 {
		t.Errorf("text: %d for %d, %v", id, due, err)
	}
	due = 0
	script.Answer(srv, func(req *tg.MessagesSendMediaRequest) (*tg.Updates, error) {
		due, _ = req.GetScheduleDate()
		return delivers(req.RandomID, 4), nil
	})
	if id, err := l.Engine.SendPoll(ctx, t1, "chat:601", 41, engine.OutPoll{Question: "Lunch?", Options: []string{"a", "b"}}, engine.SendOptions{At: tomorrow}); err != nil || id != 4 || due != 90000 {
		t.Errorf("a poll: %d for %d, %v", id, due, err)
	}
	script.Answer(srv, func(req *tg.MessagesGetScheduledHistoryRequest) (*tg.MessagesMessages, error) {
		return &tg.MessagesMessages{Messages: []tg.MessageClass{
			&tg.Message{ID: 4, PeerID: &tg.PeerChat{ChatID: 601}, Message: "later", Date: 95000, Out: true},
			&tg.Message{ID: 3, PeerID: &tg.PeerChat{ChatID: 601}, Message: "sooner", Date: 90000, Out: true}}}, nil
	})
	list, err := l.Engine.Scheduled(ctx, t1, "chat:601")
	if err != nil || len(list) != 2 || list[0].ID != 3 || !list[0].Date.Equal(tomorrow) || list[0].Digest == "" {
		t.Errorf("scheduled, the next one first: %+v %v", list, err)
	}
	var sent, dropped []int
	script.Answer(srv, func(req *tg.MessagesSendScheduledMessagesRequest) (*tg.Updates, error) {
		sent = req.ID
		gone := &tg.UpdateDeleteScheduledMessages{Peer: &tg.PeerChat{ChatID: 601}, Messages: req.ID}
		gone.SetSentMessages([]int{88})
		return &tg.Updates{Updates: []tg.UpdateClass{gone}, Date: 1}, nil
	})
	script.Answer(srv, func(req *tg.MessagesDeleteScheduledMessagesRequest) (*tg.Updates, error) {
		dropped = req.ID
		return &tg.Updates{Date: 1}, nil
	})
	// Sent, the message has a new number: the one to edit or delete it by.
	if ids, err := l.Engine.SendScheduled(ctx, t1, "chat:601", []int{3}); err != nil || !reflect.DeepEqual(sent, []int{3}) || !reflect.DeepEqual(ids, []int{88}) {
		t.Errorf("sent %v as %v: %v", sent, ids, err)
	}
	if err := l.Engine.DropScheduled(ctx, t1, "chat:601", []int{4}); err != nil || !reflect.DeepEqual(dropped, []int{4}) {
		t.Errorf("dropped %v: %v", dropped, err)
	}
	script.Answer(srv, func(*tg.MessagesSendMessageRequest) (*tg.Updates, error) {
		return nil, script.Refusal(400, "SCHEDULE_TOO_MUCH")
	})
	if _, err := l.Engine.SendTo(ctx, t1, "user:502", 42, "one more", engine.SendOptions{At: tomorrow}); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("more than Telegram keeps: %v", err)
	}
}

func TestCardsAreSent(t *testing.T) {
	l, srv := listedLane(t)
	var got *tg.MessagesSendMediaRequest
	script.Answer(srv, func(req *tg.MessagesSendMediaRequest) (*tg.Updates, error) {
		got = req
		m := &tg.Message{ID: 70, PeerID: &tg.PeerUser{UserID: 502}, Out: true, Date: 1}
		if d, ok := req.Media.(*tg.InputMediaDice); ok {
			m.SetMedia(&tg.MessageMediaDice{Value: 5, Emoticon: d.Emoticon})
		}
		return delivers(req.RandomID, 70, &tg.UpdateNewMessage{Message: m, Pts: 1, PtsCount: 0}), nil
	})
	point := &tg.InputGeoPoint{Lat: 35.7, Long: 51.4}
	for _, c := range []struct {
		card  engine.Card
		media tg.InputMediaClass
		value int
	}{
		{engine.Card{Place: &engine.Place{Lat: 35.7, Long: 51.4}}, &tg.InputMediaGeoPoint{GeoPoint: point}, 0},
		{engine.Card{Place: &engine.Place{Lat: 35.7, Long: 51.4, Title: "Cafe", Address: "1 Main St"}},
			&tg.InputMediaVenue{GeoPoint: point, Title: "Cafe", Address: "1 Main St"}, 0},
		{engine.Card{Contact: &engine.Number{Phone: "+155", FirstName: "Al", LastName: "B"}}, &tg.InputMediaContact{PhoneNumber: "+155", FirstName: "Al", LastName: "B"}, 0},
		{engine.Card{Dice: "🎯"}, &tg.InputMediaDice{Emoticon: "🎯"}, 5},
	} {
		id, value, err := l.Engine.SendCard(ctx, t1, "user:502", 44, c.card, engine.SendOptions{ReplyTo: 9, At: tomorrow})
		if err != nil || id != 70 || value != c.value || !reflect.DeepEqual(got.Media, c.media) {
			t.Errorf("%+v: %d %d %v, sent %+v", c.card, id, value, err, got.Media)
		}
		if at, _ := got.GetScheduleDate(); got.RandomID != 44 || at != 90000 || got.ReplyTo.(*tg.InputReplyToMessage).ReplyToMsgID != 9 {
			t.Errorf("%+v went with %+v", c.card, got)
		}
	}
	if _, _, err := l.Engine.SendCard(ctx, t1, "user:502", 45, engine.Card{}, engine.SendOptions{}); !errors.Is(err, engine.ErrNotSent) {
		t.Errorf("an empty card: %v", err)
	}
}

func TestVoiceAndVideoNotesAreUploadedAsSuch(t *testing.T) {
	l, srv := listedLane(t)
	var got *tg.InputMediaUploadedDocument
	script.Answer(srv, func(req *tg.MessagesUploadMediaRequest) (*tg.MessageMediaDocument, error) {
		got = req.Media.(*tg.InputMediaUploadedDocument)
		res := &tg.MessageMediaDocument{}
		res.SetDocument(&tg.Document{ID: 5, AccessHash: 6, FileReference: []byte("r"), MimeType: got.MimeType})
		return res, nil
	})
	f := outFile("note.ogg", "audio/ogg", []byte("sound"))
	f.Kind, f.Length = engine.AsVoice, 3500*time.Millisecond
	if _, err := l.Engine.Upload(ctx, t1, "user:502", f); err != nil {
		t.Fatal(err)
	}
	// With a file name it would be shown as a file.
	if want := []tg.DocumentAttributeClass{&tg.DocumentAttributeAudio{Voice: true, Duration: 4}}; got.MimeType != "audio/ogg" || !reflect.DeepEqual(got.Attributes, want) {
		t.Errorf("a voice note went up as %+v", got)
	}
	f = outFile("round.mp4", "video/mp4", []byte("film"))
	f.Kind, f.Length, f.Side = engine.AsVideoNote, 2400*time.Millisecond, 384
	if _, err := l.Engine.Upload(ctx, t1, "user:502", f); err != nil {
		t.Fatal(err)
	}
	if want := []tg.DocumentAttributeClass{&tg.DocumentAttributeVideo{RoundMessage: true, Duration: 2.4, W: 384, H: 384}}; got.MimeType != "video/mp4" || !reflect.DeepEqual(got.Attributes, want) {
		t.Errorf("a video note went up as %+v", got.Attributes)
	}
}

// Telegram hands out every chat's draft as updates.
func TestDraftsAreKept(t *testing.T) {
	l, srv := listedLane(t)
	var saved *tg.MessagesSaveDraftRequest
	script.Answer(srv, func(req *tg.MessagesSaveDraftRequest) (*tg.BoolTrue, error) {
		saved = req
		return &tg.BoolTrue{}, nil
	})
	if err := l.Engine.SaveDraft(ctx, t1, "user:502", "dear Bob", 8); err != nil || saved.Message != "dear Bob" || saved.ReplyTo.(*tg.InputReplyToMessage).ReplyToMsgID != 8 {
		t.Errorf("saved %+v: %v", saved, err)
	}
	if err := l.Engine.SaveDraft(ctx, t1, "user:502", "", 0); err != nil || saved.Message != "" || saved.ReplyTo != nil {
		t.Errorf("cleared with %+v: %v", saved, err)
	}
	draft := &tg.DraftMessage{Message: "dear Bob", Date: 1200}
	draft.SetReplyTo(&tg.InputReplyToMessage{ReplyToMsgID: 8})
	script.Answer(srv, func(*tg.MessagesGetAllDraftsRequest) (*tg.Updates, error) {
		return &tg.Updates{Updates: []tg.UpdateClass{
			&tg.UpdateDraftMessage{Peer: &tg.PeerUser{UserID: 502}, Draft: draft},
			&tg.UpdateDraftMessage{Peer: &tg.PeerUser{UserID: 501}, Draft: &tg.DraftMessageEmpty{}},
		}, Users: []tg.UserClass{person(502, "Bob"), person(501, "Alice")}, Date: 1}, nil
	})
	got, err := l.Engine.Drafts(ctx, t1)
	want := []engine.Draft{{Chat: "user:502", Title: "Bob", Text: "dear Bob", ReplyTo: 8, Date: time.Unix(1200, 0).UTC()}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("drafts: %+v %v", got, err)
	}
}

func TestTheOtherSideIsShownWhatTheAccountDoes(t *testing.T) {
	l, srv := listedLane(t)
	var action tg.SendMessageActionClass
	script.Answer(srv, func(req *tg.MessagesSetTypingRequest) (*tg.BoolTrue, error) {
		action = req.Action
		return &tg.BoolTrue{}, nil
	})
	for what, want := range map[string]tg.SendMessageActionClass{
		engine.Typing: &tg.SendMessageTypingAction{}, engine.RecordingVoice: &tg.SendMessageRecordAudioAction{},
		engine.SendingFile: &tg.SendMessageUploadDocumentAction{}, engine.DoingNothing: &tg.SendMessageCancelAction{},
	} {
		if err := l.Engine.ShowDoing(ctx, t1, "user:502", what); err != nil || !reflect.DeepEqual(action, want) {
			t.Errorf("%s: %T %v", what, action, err)
		}
	}
	if err := l.Engine.ShowDoing(ctx, t1, "user:502", "dancing"); err == nil {
		t.Error("an unknown action was shown")
	}
}

func TestEveryMessageIsUnpinned(t *testing.T) {
	l, srv := listedLane(t)
	left := 3
	script.Answer(srv, func(*tg.MessagesUnpinAllMessagesRequest) (*tg.MessagesAffectedHistory, error) {
		left--
		return &tg.MessagesAffectedHistory{Offset: left}, nil
	})
	if err := l.Engine.UnpinAll(ctx, t1, "chat:601"); err != nil || left != 0 {
		t.Errorf("%d left pinned: %v", left, err)
	}
}

// Closing sends the poll back as it was, but closed: what is left out would
// be lost.
func TestAPollIsClosedAndItsVotersListed(t *testing.T) {
	l, srv := listedLane(t)
	id, err := l.Engine.SendPoll(ctx, t1, "chat:601", 810, engine.OutPoll{Question: "Lunch?", Options: []string{"pizza", "soup"}, Multiple: true, Public: true}, engine.SendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var edit *tg.MessagesEditMessageRequest
	script.Answer(srv, func(req *tg.MessagesEditMessageRequest) (*tg.Updates, error) {
		edit = req
		return &tg.Updates{Date: 1}, nil
	})
	if err := l.Engine.ClosePoll(ctx, t1, "chat:601", id); err != nil {
		t.Fatal(err)
	}
	poll := edit.Media.(*tg.InputMediaPoll).Poll
	if edit.ID != id || !poll.Closed || !poll.MultipleChoice || !poll.PublicVoters || poll.Question.Text != "Lunch?" || len(poll.Answers) != 2 {
		t.Errorf("closed with %+v", poll)
	}
	if err := l.Engine.ClosePoll(ctx, t1, "chat:601", srv.Say(601, "no poll")); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("a message without a poll: %v", err)
	}
	script.Answer(srv, func(req *tg.MessagesGetPollVotesRequest) (*tg.MessagesVotesList, error) {
		if off, _ := req.GetOffset(); req.ID != id || off != "from-here" || req.Limit != 50 {
			t.Errorf("asked for %+v", req)
		}
		res := &tg.MessagesVotesList{Count: 3, Users: []tg.UserClass{person(501, "Alice"), person(502, "Bob")}, Votes: []tg.MessagePeerVoteClass{
			&tg.MessagePeerVoteMultiple{Peer: &tg.PeerUser{UserID: 501}, Options: [][]byte{{'0'}, {'1'}}, Date: 1300},
			&tg.MessagePeerVote{Peer: &tg.PeerUser{UserID: 502}, Option: []byte{'1'}, Date: 1301}}}
		res.SetNextOffset("go-on")
		return res, nil
	})
	page, err := l.Engine.Ballots(ctx, t1, "chat:601", id, "from-here", 900)
	want := engine.BallotPage{Count: 3, Next: "go-on", Ballots: []engine.Ballot{
		{ID: "user:501", Name: "Alice", Date: time.Unix(1300, 0).UTC(), Options: []int{0, 1}},
		{ID: "user:502", Name: "Bob", Date: time.Unix(1301, 0).UTC(), Options: []int{1}}}}
	if err != nil || !reflect.DeepEqual(page, want) {
		t.Errorf("voters: %+v %v", page, err)
	}
}

// A bot's offers live for about a minute, so a send asks again and picks
// the same one by its id and title.
func TestAnInlineResultIsSent(t *testing.T) {
	l, srv := listedLane(t)
	title := "Cat"
	script.Answer(srv, func(req *tg.MessagesGetInlineBotResultsRequest) (*tg.MessagesBotResults, error) {
		if in, ok := req.Bot.(*tg.InputUser); !ok || in.UserID != script.BotID || req.Query != "cats" {
			t.Errorf("asked %+v", req)
		}
		if _, ok := req.Peer.(*tg.InputPeerChat); !ok {
			t.Errorf("asked about %+v", req.Peer)
		}
		article := &tg.BotInlineResult{ID: "a1", Type: "article", SendMessage: &tg.BotInlineMessageText{Message: "meow"}}
		article.SetTitle(title)
		article.SetDescription("A cat")
		article.SetURL("https://example.org/cat")
		res := &tg.MessagesBotResults{QueryID: 321, Results: []tg.BotInlineResultClass{article,
			&tg.BotInlineMediaResult{ID: "p1", Type: "photo", SendMessage: &tg.BotInlineMessageMediaAuto{Message: "look"}}}, CacheTime: 60}
		res.SetNextOffset("more")
		return res, nil
	})
	page, err := l.Engine.InlineQuery(ctx, t1, "chat:601", "@shop_bot", "cats", "")
	digest := ""
	for i := range page.Results {
		if page.Results[i].Digest == "" {
			t.Errorf("result %d has no digest", i)
		}
		if i == 0 {
			digest = page.Results[i].Digest
		}
		page.Results[i].Digest = ""
	}
	want := engine.InlinePage{Next: "more", Results: []engine.InlineResult{
		{ID: "a1", Type: "article", Title: "Cat", Description: "A cat", URL: "https://example.org/cat", Text: "meow"}, {ID: "p1", Type: "photo", Text: "look"}}}
	if err != nil || !reflect.DeepEqual(page, want) {
		t.Fatalf("offers: %+v %v", page, err)
	}
	var sent *tg.MessagesSendInlineBotResultRequest
	script.Answer(srv, func(req *tg.MessagesSendInlineBotResultRequest) (*tg.Updates, error) {
		sent = req
		return delivers(req.RandomID, 71), nil
	})
	id, err := l.Engine.SendInline(ctx, t1, "chat:601", 50, "@shop_bot", "cats", "a1", "Cat", "", engine.SendOptions{ReplyTo: 9})
	if err != nil || id != 71 || sent.QueryID != 321 || sent.ID != "a1" || sent.RandomID != 50 || sent.ReplyTo == nil {
		t.Errorf("sent %+v as %d: %v", sent, id, err)
	}
	// The same words with another message behind them is not what was chosen.
	sent = nil
	if _, err := l.Engine.SendInline(ctx, t1, "chat:601", 53, "@shop_bot", "cats", "a1", "Cat", "0"+digest[1:]+"x", engine.SendOptions{}); !errors.Is(err, engine.ErrNotSent) || sent != nil {
		t.Errorf("a result with another content was sent: %+v %v", sent, err)
	}
	if _, err := l.Engine.SendInline(ctx, t1, "chat:601", 54, "@shop_bot", "cats", "a1", "Cat", digest, engine.SendOptions{}); err != nil || sent == nil {
		t.Errorf("the result that was chosen: %v", err)
	}
	// The bot now offers something else under that id.
	sent, title = nil, "Dog"
	if _, err := l.Engine.SendInline(ctx, t1, "chat:601", 51, "@shop_bot", "cats", "a1", "Cat", "", engine.SendOptions{}); !errors.Is(err, engine.ErrNotSent) || sent != nil {
		t.Errorf("another result was sent: %+v %v", sent, err)
	}
	// Asked twice a bot can count twice, so a query is not repeated.
	asked := 0
	script.Answer(srv, func(*tg.MessagesGetInlineBotResultsRequest) (*tg.MessagesBotResults, error) {
		asked++
		return nil, script.Refusal(500, "INTERNAL")
	})
	if _, err := l.Engine.InlineQuery(ctx, t1, "chat:601", "@shop_bot", "cats", ""); !errors.Is(err, engine.ErrUnavailable) || asked != 1 {
		t.Errorf("asked %d times: %v", asked, err)
	}
	if _, err := l.Engine.SendInline(ctx, t1, "chat:601", 52, "@shop_bot", "cats", "a1", "Dog", "", engine.SendOptions{}); !errors.Is(err, engine.ErrNotSent) {
		t.Errorf("a send whose query got no answer: %v", err)
	}
}

func TestALinksPreview(t *testing.T) {
	l, srv := listedLane(t)
	var page tg.WebPageClass
	script.Answer(srv, func(req *tg.MessagesGetWebPagePreviewRequest) (*tg.MessagesWebPagePreview, error) {
		if req.Message != "https://example.org/" {
			t.Errorf("asked about %q", req.Message)
		}
		if page == nil {
			return &tg.MessagesWebPagePreview{Media: &tg.MessageMediaEmpty{}}, nil
		}
		return &tg.MessagesWebPagePreview{Media: &tg.MessageMediaWebPage{Webpage: page}}, nil
	})
	full := &tg.WebPage{ID: 1, URL: "https://example.org/", DisplayURL: "example.org"}
	full.SetType("article")
	full.SetSiteName("Example")
	full.SetTitle("A title")
	full.SetDescription("Words")
	full.SetAuthor("Someone")
	const url = "https://example.org/"
	for _, c := range []struct {
		page tg.WebPageClass
		want engine.LinkPreview
	}{
		{full, engine.LinkPreview{URL: url, Site: "Example", Type: "article", Title: "A title", Description: "Words", Author: "Someone"}},
		{&tg.WebPagePending{ID: 1, Date: 5}, engine.LinkPreview{URL: url, Pending: true}},
		{&tg.WebPageEmpty{ID: 1}, engine.LinkPreview{URL: url, None: true}},
		{nil, engine.LinkPreview{URL: url, None: true}},
	} {
		page = c.page
		if got, err := l.Engine.LinkPreview(ctx, t1, url); err != nil || got != c.want {
			t.Errorf("%T: %+v %v", c.page, got, err)
		}
	}
}

func TestMessagesAreTranslated(t *testing.T) {
	l, srv := listedLane(t)
	script.Answer(srv, func(req *tg.MessagesGetMessagesRequest) (*tg.MessagesMessages, error) {
		out := &tg.MessagesMessages{}
		for _, id := range req.ID {
			out.Messages = append(out.Messages, &tg.Message{ID: id.(*tg.InputMessageID).ID, PeerID: &tg.PeerUser{UserID: 501}})
		}
		return out, nil
	})
	script.Answer(srv, func(req *tg.MessagesTranslateTextRequest) (*tg.MessagesTranslateResult, error) {
		if ids, _ := req.GetID(); !reflect.DeepEqual(ids, []int{5, 6}) || req.ToLang != "en" || req.Peer == nil {
			t.Errorf("asked for %+v", req)
		}
		return &tg.MessagesTranslateResult{Result: []tg.TextWithEntities{{Text: "hello"}, {Text: "world"}}}, nil
	})
	if got, err := l.Engine.Translate(ctx, t1, "user:501", []int{5, 6}, "en"); err != nil || !reflect.DeepEqual(got, []string{"hello", "world"}) {
		t.Errorf("translated: %q %v", got, err)
	}
	script.Answer(srv, func(*tg.MessagesTranslateTextRequest) (*tg.MessagesTranslateResult, error) {
		return nil, script.Refusal(400, "PREMIUM_ACCOUNT_REQUIRED")
	})
	if _, err := l.Engine.Translate(ctx, t1, "user:501", []int{5}, "en"); !errors.Is(err, engine.ErrDenied) {
		t.Errorf("without Premium: %v", err)
	}
}

// A table goes out as Telegram's own, not as text: numbers to the right,
// links that can be opened.
func TestTablesAreSent(t *testing.T) {
	l, srv := listedLane(t)
	var got *tg.MessagesSendMessageRequest
	script.Answer(srv, func(req *tg.MessagesSendMessageRequest) (*tg.Updates, error) {
		got = req
		return delivers(req.RandomID, 72), nil
	})
	id, err := l.Engine.SendTables(ctx, t1, "user:502", 60, []engine.Table{
		{Title: "Channels", Columns: []string{"Members", "Link"}, Rows: [][]string{{"4,612,901", "https://t.me/one"}, {"12", "none"}}},
		{Columns: []string{"A"}, Rows: [][]string{{"x"}}}}, engine.SendOptions{ReplyTo: 9})
	if err != nil || id != 72 || got.RandomID != 60 || got.ReplyTo == nil || got.Message != "" {
		t.Fatalf("sent %+v as %d: %v", got, id, err)
	}
	blocks := got.RichMessage.(*tg.InputRichMessage).Blocks
	if len(blocks) != 2 {
		t.Fatalf("%d blocks", len(blocks))
	}
	table := blocks[0].(*tg.PageBlockTable)
	if !table.Bordered || table.Title.(*tg.TextPlain).Text != "Channels" || len(table.Rows) != 3 {
		t.Errorf("table: %+v", table)
	}
	head, first, last := table.Rows[0].Cells, table.Rows[1].Cells, table.Rows[2].Cells
	if !head[0].Header || !head[0].AlignRight || head[1].AlignRight || first[0].Header || !first[0].AlignRight || first[1].AlignRight {
		t.Errorf("cells: %+v %+v", head, first)
	}
	if u, ok := first[1].Text.(*tg.TextURL); !ok || u.URL != "https://t.me/one" || u.Text.(*tg.TextPlain).Text != "t.me/one" {
		t.Errorf("a link: %+v", first[1].Text)
	}
	if last[1].Text.(*tg.TextPlain).Text != "none" {
		t.Errorf("a plain cell: %+v", last[1].Text)
	}
	if _, ok := blocks[1].(*tg.PageBlockTable).Title.(*tg.TextEmpty); !ok {
		t.Errorf("a table without a title: %+v", blocks[1])
	}
	// As seen live on an account without Premium.
	script.Answer(srv, func(*tg.MessagesSendMessageRequest) (*tg.Updates, error) {
		return nil, script.Refusal(400, "RICH_MESSAGE_UNSUPPORTED")
	})
	if _, err := l.Engine.SendTables(ctx, t1, "user:502", 61, []engine.Table{{Columns: []string{"A"}, Rows: [][]string{{"x"}}}}, engine.SendOptions{}); !errors.Is(err, engine.ErrDenied) {
		t.Errorf("without Premium: %v", err)
	}
}

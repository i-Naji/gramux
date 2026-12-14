package app_test

import (
	"context"
	"encoding/base64"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/media"
	"github.com/i-Naji/gramux/internal/media/mediatest"
	"github.com/i-Naji/gramux/internal/policy"
)

// planner may also see and delete what is scheduled for Bob.
var planner = policy.Grant{Name: "planner", Tenant: "T1", Accounts: []string{"U1"}, ReadChats: []string{"user:502"}, SendTo: []string{"user:502"},
	Scopes: []string{policy.ScopeSend, policy.ScopeRead, policy.ScopeDelete}}

// writer may write to Bob, read Alice, and use the shop bot.
var writer = policy.Grant{Name: "writer", Tenant: "T1", Accounts: []string{"U1"}, ReadChats: []string{"user:501"}, SendTo: []string{"user:502"},
	Scopes: []string{policy.ScopeSend, policy.ScopeRead, policy.ScopeInteract}, Bots: []string{"@shop_bot"}}

func TestAMessageIsLeftForLater(t *testing.T) {
	w := extrasWorld(t)
	due := w.clk.Now().Add(24 * time.Hour)
	in := app.ChatSendRequest{Text: "good morning", SendAt: due, IdempotencyKey: "m"}
	res, err := w.svc.ChatSend(ctx, writer, "U1", "user:502", in)
	if err != nil || !res.ScheduledFor.Equal(due) || !w.eng.LastOptions.At.Equal(due) {
		t.Fatalf("scheduled: %+v %v, engine %+v", res, err, w.eng.LastOptions)
	}
	// Asked again after it went out, the key still answers.
	w.clk.Add(48 * time.Hour)
	if again, err := w.svc.ChatSend(ctx, writer, "U1", "user:502", in); err != nil || !again.Repeated || !again.ScheduledFor.Equal(due) {
		t.Errorf("the same key after its time: %+v %v", again, err)
	}
	data := base64.StdEncoding.EncodeToString([]byte("x"))
	due = w.clk.Now().Add(time.Hour)
	for name, run := range map[string]func(at time.Time) (app.ActionResult, error){
		"file": func(at time.Time) (app.ActionResult, error) {
			return w.svc.ChatSendFile(ctx, writer, "U1", "user:502", app.FileSendRequest{Data: data, Name: "a.txt", SendAt: at})
		},
		"album": func(at time.Time) (app.ActionResult, error) {
			return w.svc.AlbumSend(ctx, writer, "U1", "user:502", app.AlbumRequest{Files: []app.FileSendRequest{{Data: data, Name: "a.txt"}, {Data: data, Name: "b.txt"}}, SendAt: at})
		},
		"poll": func(at time.Time) (app.ActionResult, error) {
			return w.svc.PollSend(ctx, writer, "U1", "user:502", app.PollRequest{Question: "Lunch?", Options: []string{"a", "b"}, SendAt: at})
		},
		"card": func(at time.Time) (app.ActionResult, error) {
			return w.svc.CardSend(ctx, writer, "U1", "user:502", app.CardRequest{Card: engine.Card{Dice: "🎲"}, SendAt: at})
		},
		"inline": func(at time.Time) (app.ActionResult, error) {
			return w.svc.InlineSend(ctx, writer, "U1", "user:502", app.InlineSendRequest{Bot: "@shop_bot", Query: "cats", ResultID: "a1", Title: "Cat", SendAt: at})
		},
	} {
		w.eng.LastOptions = engine.SendOptions{}
		if res, err := run(due); err != nil || !res.ScheduledFor.Equal(due) || !w.eng.LastOptions.At.Equal(due) {
			t.Errorf("%s: %+v %v, engine %+v", name, res, err, w.eng.LastOptions)
		}
		for when, at := range map[string]time.Time{"in the past": w.clk.Now().Add(-time.Hour), "now": w.clk.Now().Add(10 * time.Second), "in two years": w.clk.Now().Add(800 * 24 * time.Hour)} {
			var input *app.InputError
			if _, err := run(at); !errors.As(err, &input) || input.Field != "send_at" {
				t.Errorf("%s %s: %v", name, when, err)
			}
		}
	}
}

func TestScheduledMessagesAndDraftsAreManaged(t *testing.T) {
	w := extrasWorld(t)
	list, err := w.svc.ScheduledList(ctx, planner, "U1", "user:502")
	if err != nil || len(list.Messages) != 1 || list.Messages[0].ID != 3 {
		t.Errorf("scheduled: %+v %v", list, err)
	}
	for _, c := range []struct {
		do, ask string
	}{{"send_now", "scheduled now user:502 [3]"}, {"delete", "scheduled drop user:502 [3]"}} {
		if res, err := w.svc.ScheduledChange(ctx, planner, "U1", "user:502", app.ScheduledRequest{MessageIDs: []int{3}, Do: c.do}); err != nil || w.eng.LastAsk != c.ask || len(res.MessageIDs) != 1 || (c.do == "send_now") != (len(res.SentIDs) == 1) {
			t.Errorf("%s: %+v %v, asked %q", c.do, res, err, w.eng.LastAsk)
		}
	}
	// The person may be in the middle of writing: their draft is theirs.
	w.eng.DraftIn = "user:502"
	var input *app.InputError
	if _, err := w.svc.DraftSave(ctx, writer, "U1", "user:502", app.DraftRequest{Text: "dear Bob"}); !errors.As(err, &input) || input.Field != "replace" {
		t.Errorf("over the person's own draft: %v", err)
	}
	if _, err := w.svc.DraftSave(ctx, writer, "U1", "user:502", app.DraftRequest{Text: "dear Bob", ReplyTo: 4, Replace: true}); err != nil || w.eng.LastAsk != `draft user:502 "dear Bob" 4` {
		t.Errorf("replacing it: %v, asked %q", err, w.eng.LastAsk)
	}
	w.eng.DraftIn = ""
	if _, err := w.svc.DraftSave(ctx, writer, "U1", "user:502", app.DraftRequest{Text: "hi"}); err != nil || w.eng.LastAsk != `draft user:502 "hi" 0` {
		t.Errorf("where there is none: %v", err)
	}
	if _, err := w.svc.DraftClear(ctx, writer, "U1", "user:502"); err != nil || w.eng.LastAsk != `draft user:502 "" 0` {
		t.Errorf("clearing: %v", err)
	}
	// Drafts are what the person wrote: only those of chats on the read list.
	w.eng.DraftIn = "user:502"
	if got, err := w.svc.DraftList(ctx, writer, "U1"); err != nil || len(got.Drafts) != 0 {
		t.Errorf("a draft in a chat off the read list: %+v %v", got, err)
	}
	w.eng.DraftIn = "user:501"
	if got, err := w.svc.DraftList(ctx, writer, "U1"); err != nil || len(got.Drafts) != 1 || got.Drafts[0].Text != "half a thought" {
		t.Errorf("drafts: %+v %v", got, err)
	}
}

// What the other side sees is renewed every few seconds and always taken
// away at the end.
func TestTypingIsShownForAWhileAndTakenAway(t *testing.T) {
	w := extrasWorld(t)
	var waits []time.Duration
	w.svc.Pause = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	if _, err := w.svc.ShowDoing(ctx, writer, "U1", "user:502", app.DoingRequest{Seconds: 9}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"typing", "typing", "typing", "nothing"}; !reflect.DeepEqual(w.eng.Doings, want) {
		t.Errorf("shown %v, want %v", w.eng.Doings, want)
	}
	if want := []time.Duration{4 * time.Second, 4 * time.Second, time.Second}; !reflect.DeepEqual(waits, want) {
		t.Errorf("renewed after %v, want %v", waits, want)
	}
	// Also when the caller goes away in the middle.
	w.eng.Doings = nil
	gone, cancel := context.WithCancel(ctx)
	w.svc.Pause = func(context.Context, time.Duration) error { cancel(); return gone.Err() }
	if _, err := w.svc.ShowDoing(gone, writer, "U1", "user:502", app.DoingRequest{As: "recording_voice"}); !errors.Is(err, context.Canceled) {
		t.Errorf("a caller that went away: %v", err)
	}
	if want := []string{"recording_voice", "nothing"}; !reflect.DeepEqual(w.eng.Doings, want) {
		t.Errorf("shown %v, want %v", w.eng.Doings, want)
	}
	// One at a time in a chat: two would take each other's away.
	var second error
	var once sync.Once
	w.svc.Pause = func(context.Context, time.Duration) error {
		once.Do(func() { _, second = w.svc.ShowDoing(ctx, writer, "U1", "user:502", app.DoingRequest{}) })
		return nil
	}
	if _, err := w.svc.ShowDoing(ctx, writer, "U1", "user:502", app.DoingRequest{}); err != nil {
		t.Fatal(err)
	}
	var input *app.InputError
	if !errors.As(second, &input) || input.Field != "chat" {
		t.Errorf("a second one at the same time: %v", second)
	}
	if _, err := w.svc.ShowDoing(ctx, writer, "U1", "user:502", app.DoingRequest{Seconds: 1}); err != nil {
		t.Errorf("one after the other: %v", err)
	}
}

func TestCardsAndInlineResultsAreSentOnce(t *testing.T) {
	w := extrasWorld(t)
	in := app.CardRequest{Card: engine.Card{Dice: "🎯"}, IdempotencyKey: "d"}
	res, err := w.svc.CardSend(ctx, writer, "U1", "user:502", in)
	if err != nil || res.Value != 5 || res.MessageID == 0 {
		t.Fatalf("dice: %+v %v", res, err)
	}
	if again, err := w.svc.CardSend(ctx, writer, "U1", "user:502", in); err != nil || !again.Repeated || again.Value != 5 || w.eng.Calls["card:user:502"] != 1 {
		t.Errorf("thrown again: %+v %v, %d sends", again, err, w.eng.Calls["card:user:502"])
	}
	offers, err := w.svc.InlineQuery(ctx, writer, "U1", "user:502", app.InlineRequest{Bot: "shop_bot", Query: "cats"})
	if err != nil || len(offers.Results) != 1 || offers.Results[0].ID != "a1" || w.eng.LastAsk != `inline user:502 @shop_bot "cats" ""` {
		t.Fatalf("offers: %+v %v, asked %q", offers, err, w.eng.LastAsk)
	}
	pick := app.InlineSendRequest{Bot: "@shop_bot", Query: "cats", ResultID: "a1", Title: "Cat", ReplyTo: 4, IdempotencyKey: "c"}
	if res, err := w.svc.InlineSend(ctx, writer, "U1", "user:502", pick); err != nil || res.MessageID == 0 || w.eng.LastOptions.ReplyTo != 4 {
		t.Errorf("sent: %+v %v", res, err)
	}
	if again, err := w.svc.InlineSend(ctx, writer, "U1", "user:502", pick); err != nil || !again.Repeated || w.eng.Calls["inline:user:502"] != 1 {
		t.Errorf("sent again: %+v %v", again, err)
	}
}

func TestPollsAreClosedAndUnpinnedAll(t *testing.T) {
	w := extrasWorld(t)
	if res, err := w.svc.PollClose(ctx, writer, "U1", "user:502", 20); err != nil || res.Done != "closed" || w.eng.LastAsk != "close user:502 20" {
		t.Errorf("close: %+v %v, asked %q", res, err, w.eng.LastAsk)
	}
	if page, err := w.svc.PollVoters(ctx, writer, "U1", "user:501", 20, app.VotersQuery{Cursor: "x"}); err != nil || len(page.Ballots) != 1 || w.eng.LastAsk != `voters user:501 20 "x" 50` {
		t.Errorf("voters: %+v %v, asked %q", page, err, w.eng.LastAsk)
	}
	if res, err := w.svc.UnpinAll(ctx, writer, "U1", "user:502"); err != nil || res.Done != "unpinned" || w.eng.LastAsk != "unpin all user:502 " {
		t.Errorf("unpin all: %+v %v, asked %q", res, err, w.eng.LastAsk)
	}
}

func TestLinksAndLanguages(t *testing.T) {
	w := extrasWorld(t)
	if p, err := w.svc.LinkPreview(ctx, writer, "U1", app.LinkQuery{URL: "https://example.org/a"}); err != nil || p.Title != "A title" {
		t.Errorf("preview: %+v %v", p, err)
	}
	for _, url := range []string{"", "example.org", "ftp://example.org/", "file:///etc/passwd", "http://localhost/", "http://127.0.0.1:8787/v1", "http://10.0.0.4/",
		"http://169.254.169.254/latest", "http://[::1]/", "http://[fd00::1]/", "http://0.0.0.0/", "http://100.100.1.2/", "http://mini.local/", "http://db.internal/", "http://nas/",
		"https://me:secret@example.org/", "https://example.org/" + strings.Repeat("a", 3000)} {
		var input *app.InputError
		if _, err := w.svc.LinkPreview(ctx, writer, "U1", app.LinkQuery{URL: url}); !errors.As(err, &input) || input.Field != "url" {
			t.Errorf("%.60q: %v", url, err)
		}
	}
	got, err := w.svc.Translate(ctx, writer, "U1", "user:501", app.TranslateRequest{MessageIDs: []int{5, 6}, To: "en"})
	if err != nil || len(got.Messages) != 2 || got.Messages[1].ID != 6 || got.Messages[1].Text != "en of 6" {
		t.Errorf("translated: %+v %v", got, err)
	}
}

func TestVoiceAndVideoNotesAreCheckedBeforeTheyGoUp(t *testing.T) {
	w := extrasWorld(t)
	send := func(data []byte, name, as string) error {
		_, err := w.svc.ChatSendFile(ctx, writer, "U1", "user:502", app.FileSendRequest{Data: base64.StdEncoding.EncodeToString(data), Name: name, As: as})
		return err
	}
	if err := send(mediatest.Voice(3*time.Second), "a.ogg", "voice"); err != nil || w.eng.LastFile.Kind != engine.AsVoice ||
		w.eng.LastFile.Length != 3*time.Second || w.eng.LastFile.MimeType != "audio/ogg" {
		t.Errorf("a voice note: %v, engine %+v", err, w.eng.LastFile)
	}
	if err := send(mediatest.Video(media.Video{Width: 384, Height: 384, Length: 12 * time.Second}), "a.mp4", "video_note"); err != nil ||
		w.eng.LastFile.Side != 384 || w.eng.LastFile.Length != 12*time.Second || w.eng.LastFile.MimeType != "video/mp4" {
		t.Errorf("a video note: %v, engine %+v", err, w.eng.LastFile)
	}
	uploads := w.eng.Calls["upload"]
	for name, c := range map[string]struct {
		data []byte
		as   string
	}{
		"an mp3 as voice": {[]byte("ID3 not ogg"), "voice"}, "a picture as video note": {[]byte("\xff\xd8\xff\xe0"), "video_note"},
		"not square":  {mediatest.Video(media.Video{Width: 640, Height: 360, Length: time.Second}), "video_note"},
		"too large":   {mediatest.Video(media.Video{Width: 720, Height: 720, Length: time.Second}), "video_note"},
		"too long":    {mediatest.Video(media.Video{Width: 384, Height: 384, Length: 61 * time.Second}), "video_note"},
		"no such way": {[]byte("x"), "sticker"},
	} {
		var input *app.InputError
		if err := send(c.data, "f", c.as); !errors.As(err, &input) || input.Field != "as" {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := w.eng.Calls["upload"] - uploads; n != 0 {
		t.Errorf("%d of them went up", n)
	}
	voice := base64.StdEncoding.EncodeToString(mediatest.Voice(time.Second))
	var input *app.InputError
	if _, err := w.svc.AlbumSend(ctx, writer, "U1", "user:502", app.AlbumRequest{Files: []app.FileSendRequest{{Data: voice, Name: "a.ogg", As: "voice"}, {Data: voice, Name: "b.ogg", As: "voice"}}}); !errors.As(err, &input) || input.Field != "files.as" {
		t.Errorf("an album of voice notes: %v", err)
	}
}

// None of these writes to a chat off the send list, reads one off the read
// list, or works without its scope.
func TestComposingNeedsTheGrant(t *testing.T) {
	w := extrasWorld(t)
	send := map[string]func(g policy.Grant, chat string) error{
		"card": func(g policy.Grant, c string) error {
			_, err := w.svc.CardSend(ctx, g, "U1", c, app.CardRequest{Card: engine.Card{Dice: "🎲"}})
			return err
		},
		"scheduled change": func(g policy.Grant, c string) error {
			_, err := w.svc.ScheduledChange(ctx, g, "U1", c, app.ScheduledRequest{MessageIDs: []int{3}, Do: "send_now"})
			return err
		},
		"draft": func(g policy.Grant, c string) error {
			_, err := w.svc.DraftSave(ctx, g, "U1", c, app.DraftRequest{Text: "x", Replace: true})
			return err
		},
		"draft clear": func(g policy.Grant, c string) error { _, err := w.svc.DraftClear(ctx, g, "U1", c); return err },
		"typing": func(g policy.Grant, c string) error {
			_, err := w.svc.ShowDoing(ctx, g, "U1", c, app.DoingRequest{Seconds: 1})
			return err
		},
		"close":     func(g policy.Grant, c string) error { _, err := w.svc.PollClose(ctx, g, "U1", c, 20); return err },
		"unpin all": func(g policy.Grant, c string) error { _, err := w.svc.UnpinAll(ctx, g, "U1", c); return err },
		"inline query": func(g policy.Grant, c string) error {
			_, err := w.svc.InlineQuery(ctx, g, "U1", c, app.InlineRequest{Bot: "@shop_bot", Query: "cats"})
			return err
		},
		"inline send": func(g policy.Grant, c string) error {
			_, err := w.svc.InlineSend(ctx, g, "U1", c, app.InlineSendRequest{Bot: "@shop_bot", Query: "cats", ResultID: "a1", Title: "Cat"})
			return err
		},
	}
	w.svc.Pause = func(context.Context, time.Duration) error { return nil }
	for name, run := range send {
		if err := run(writer, "user:502"); err != nil {
			t.Errorf("%s with the grant: %v", name, err)
		}
		if err := run(writer, "user:501"); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s off the send list: %v", name, err)
		}
		if err := run(without(writer, policy.ScopeSend), "user:502"); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s without the send scope: %v", name, err)
		}
	}
	stranger := writer
	stranger.Bots = []string{"@other_bot"}
	for _, g := range []policy.Grant{stranger, without(writer, policy.ScopeInteract)} {
		for _, name := range []string{"inline query", "inline send"} {
			if err := send[name](g, "user:502"); !errors.Is(err, policy.ErrForbidden) {
				t.Errorf("%s of a bot off the list: %v", name, err)
			}
		}
	}
	read := map[string]func(g policy.Grant, chat string) error{
		"voters": func(g policy.Grant, c string) error {
			_, err := w.svc.PollVoters(ctx, g, "U1", c, 20, app.VotersQuery{})
			return err
		},
		"translate": func(g policy.Grant, c string) error {
			_, err := w.svc.Translate(ctx, g, "U1", c, app.TranslateRequest{MessageIDs: []int{5}, To: "en"})
			return err
		},
	}
	for name, run := range read {
		if err := run(writer, "user:502"); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s off the read list: %v", name, err)
		}
		if err := run(without(writer, policy.ScopeRead), "user:501"); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s without the read scope: %v", name, err)
		}
	}
	if _, err := w.svc.LinkPreview(ctx, without(writer, policy.ScopeSend), "U1", app.LinkQuery{URL: "https://example.org/"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a link's preview without the send scope: %v", err)
	}
	if _, err := w.svc.DraftList(ctx, without(writer, policy.ScopeRead), "U1"); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("drafts without the read scope: %v", err)
	}
}

func TestTablesAreSentOnce(t *testing.T) {
	w := extrasWorld(t)
	good := engine.Table{Title: "T", Columns: []string{"A", "B"}, Rows: [][]string{{"1", "2"}}}
	in := app.TablesRequest{Tables: []engine.Table{good}, IdempotencyKey: "t"}
	res, err := w.svc.TablesSend(ctx, writer, "U1", "user:502", in)
	if err != nil || res.MessageID == 0 || !reflect.DeepEqual(w.eng.LastTables, in.Tables) {
		t.Fatalf("sent: %+v %v", res, err)
	}
	if again, err := w.svc.TablesSend(ctx, writer, "U1", "user:502", in); err != nil || !again.Repeated || w.eng.Calls["table:user:502"] != 1 {
		t.Errorf("again: %+v %v", again, err)
	}
	if _, err := w.svc.TablesSend(ctx, writer, "U1", "user:501", in); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("off the send list: %v", err)
	}
	if _, err := w.svc.TablesSend(ctx, without(writer, policy.ScopeSend), "U1", "user:502", in); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("without the send scope: %v", err)
	}
	long := good
	long.Rows = [][]string{{strings.Repeat("a", 33000), "b"}}
	for name, tables := range map[string][]engine.Table{
		"none": nil, "no columns": {{Rows: [][]string{{}}}}, "no rows": {{Columns: []string{"A"}}},
		"a short row":   {{Columns: []string{"A", "B"}, Rows: [][]string{{"1"}}}},
		"many columns":  {{Columns: make([]string, 21), Rows: [][]string{make([]string, 21)}}},
		"many rows":     {{Columns: []string{"A"}, Rows: slices.Repeat([][]string{{"1"}}, 490)}},
		"too much text": {long},
	} {
		var input *app.InputError
		if _, err := w.svc.TablesSend(ctx, writer, "U1", "user:502", app.TablesRequest{Tables: tables}); !errors.As(err, &input) || input.Field != "tables" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

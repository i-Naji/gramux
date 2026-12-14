package app_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
)

func extrasWorld(t *testing.T) *world {
	t.Helper()
	w, _ := fileSendWorld(t)
	w.svc.Chats = w.eng
	w.svc.Chats = w.eng
	return w
}

func TestAMessageIsPinnedInASendChat(t *testing.T) {
	w := extrasWorld(t)
	res, err := w.svc.MessagePin(ctx, sender, "U1", "user:502", 20, app.PinRequest{})
	if err != nil || res.Done != "pinned" || w.eng.LastPin != "user:502 20 pin" {
		t.Fatalf("pin: %+v %v, engine %q", res, err, w.eng.LastPin)
	}
	if res, err := w.svc.MessagePin(ctx, sender, "U1", "user:502", 20, app.PinRequest{Unpin: true}); err != nil || res.Done != "unpinned" || w.eng.LastPin != "user:502 20 unpin" {
		t.Errorf("unpin: %+v %v", res, err)
	}
	if _, err := w.svc.MessagePin(ctx, sender, "U1", "user:501", 11, app.PinRequest{}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a chat off the send list: %v", err)
	}
	reads := reader
	reads.Scopes = []string{policy.ScopeRead}
	if _, err := w.svc.MessagePin(ctx, reads, "U1", "user:501", 11, app.PinRequest{}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("without the send scope: %v", err)
	}
}

func TestPinnedMessagesAndContextAreReadFromAReadChat(t *testing.T) {
	w := extrasWorld(t)
	if _, err := w.svc.MessagePin(ctx, policy.Grant{Name: "p", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeSend}, SendTo: []string{"user:501"}}, "U1", "user:501", 9, app.PinRequest{}); err != nil {
		t.Fatal(err)
	}
	pinned, err := w.svc.PinnedList(ctx, reader, "U1", "user:501")
	if err != nil || len(pinned.Messages) != 1 || pinned.Messages[0].ID != 9 {
		t.Fatalf("pinned: %+v %v", pinned, err)
	}
	view, err := w.svc.MessageContext(ctx, reader, "U1", "user:501", 9, app.ContextQuery{Around: 1})
	if err != nil || len(view.Messages) != 3 || view.Messages[1].ID != 9 {
		t.Fatalf("context: %+v %v", view, err)
	}
	if _, err := w.svc.MessageContext(ctx, reader, "U1", "user:501", 9, app.ContextQuery{Around: 500}); err != nil || w.eng.LastAround != app.MaxAround {
		t.Errorf("a context over the cap asked the engine for %d: %v", w.eng.LastAround, err)
	}
	for name, run := range map[string]func() error{
		"pinned off the read list": func() error { _, err := w.svc.PinnedList(ctx, reader, "U1", "user:502"); return err },
		"context off the read list": func() error {
			_, err := w.svc.MessageContext(ctx, reader, "U1", "user:502", 20, app.ContextQuery{})
			return err
		},
	} {
		if err := run(); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A wait on every chat shows only what arrives in chats the grant may read.
func TestAWaitOnAllChatsKeepsToTheReadList(t *testing.T) {
	w := extrasWorld(t)
	view, err := w.svc.WaitAll(ctx, reader, "U1", app.WaitAllQuery{WaitSeconds: 9})
	if err != nil || len(view.Messages) != 1 || view.Messages[0].Chat != "user:501" || view.TimedOut {
		t.Fatalf("wait: %+v %v", view, err)
	}
	if w.eng.LastWait != 9*time.Second {
		t.Errorf("waited %s", w.eng.LastWait)
	}
	none := reader
	none.ReadChats = nil
	if _, err := w.svc.WaitAll(ctx, none, "U1", app.WaitAllQuery{}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("an empty read list: %v", err)
	}
}

func TestAPollIsSentOnceAndVotedOn(t *testing.T) {
	w := extrasWorld(t)
	in := app.PollRequest{Question: "Lunch?", Options: []string{"pizza", "soup"}, IdempotencyKey: "lunch"}
	res, err := w.svc.PollSend(ctx, sender, "U1", "user:502", in)
	if err != nil || res.State != app.ActionDone || res.MessageID == 0 || w.eng.LastPoll.Question != "Lunch?" {
		t.Fatalf("poll: %+v %v", res, err)
	}
	if again, err := w.svc.PollSend(ctx, sender, "U1", "user:502", in); err != nil || !again.Repeated || w.eng.Calls["poll:user:502"] != 1 {
		t.Errorf("the same key again: %+v %v", again, err)
	}
	if _, err := w.svc.PollVote(ctx, sender, "U1", "user:502", res.MessageID, app.VoteRequest{Options: []int{1}}); err != nil || w.eng.LastVote != "user:502 [1]" {
		t.Errorf("vote: %v, engine %q", err, w.eng.LastVote)
	}
	var input *app.InputError
	for field, bad := range map[string]app.PollRequest{
		"question": {Options: []string{"a", "b"}},
		"options":  {Question: "q", Options: []string{"only one"}},
		"correct":  {Question: "q", Options: []string{"a", "b"}, Quiz: true, Correct: 2},
		"multiple": {Question: "q", Options: []string{"a", "b"}, Quiz: true, Multiple: true},
	} {
		if _, err := w.svc.PollSend(ctx, sender, "U1", "user:502", bad); !errors.As(err, &input) || input.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
	if _, err := w.svc.PollVote(ctx, sender, "U1", "user:502", 20, app.VoteRequest{Options: []int{0, 0}}); !errors.As(err, &input) || input.Field != "options" {
		t.Errorf("an answer twice: %v", err)
	}
	if _, err := w.svc.PollSend(ctx, sender, "U1", "user:501", in); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a poll off the send list: %v", err)
	}
}

var organizer = policy.Grant{Name: "organizer", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeOrganize}, ReadChats: []string{"user:501", "chat:601"}}

func TestAChatOnTheReadListIsOrganized(t *testing.T) {
	w := extrasWorld(t)
	until := w.clk.Now().Add(time.Hour)
	for _, c := range []struct {
		in   app.OrganizeRequest
		chat string
		want string
	}{
		{app.OrganizeRequest{Do: "archive"}, "user:501", "user:501 archive"},
		{app.OrganizeRequest{Do: "mute", Until: until}, "user:501", "user:501 mute " + until.UTC().Format(time.RFC3339)},
		{app.OrganizeRequest{Do: "mute"}, "user:501", "user:501 mute for ever"},
		{app.OrganizeRequest{Do: "pin"}, "user:501", "user:501 pin"},
		{app.OrganizeRequest{Do: "leave"}, "chat:601", "chat:601 leave"},
	} {
		res, err := w.svc.ChatOrganize(ctx, organizer, "U1", c.chat, c.in)
		if err != nil || res.Done != c.in.Do || w.eng.LastOrganize != c.want {
			t.Errorf("%+v: %+v %v, engine %q", c.in, res, err, w.eng.LastOrganize)
		}
	}
	var input *app.InputError
	for name, in := range map[string]app.OrganizeRequest{
		"an unknown step":      {Do: "explode"},
		"until without muting": {Do: "archive", Until: until},
		"until in the past":    {Do: "mute", Until: w.clk.Now().Add(-time.Hour)},
	} {
		if _, err := w.svc.ChatOrganize(ctx, organizer, "U1", "user:501", in); !errors.As(err, &input) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := w.svc.ChatOrganize(ctx, organizer, "U1", "user:502", app.OrganizeRequest{Do: "archive"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a chat off the read list: %v", err)
	}
	if _, err := w.svc.ChatOrganize(ctx, reader, "U1", "user:501", app.OrganizeRequest{Do: "archive"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("without the organize scope: %v", err)
	}
}

// A transcription Telegram is still working on is asked for again.
func TestAVoiceNoteIsTranscribedWhenTelegramIsDone(t *testing.T) {
	w := extrasWorld(t)
	res, err := w.svc.Transcribe(ctx, reader, "U1", "user:501", 8)
	if err != nil || res.Text != "hello from a voice note" || res.Pending {
		t.Fatalf("transcribe: %+v %v", res, err)
	}
	if n := w.eng.Calls["transcribe"]; n != 2 {
		t.Errorf("asked Telegram %d times, want 2", n)
	}
	if _, err := w.svc.Transcribe(ctx, reader, "U1", "user:502", 20); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a chat off the read list: %v", err)
	}
}

func TestAnAlbumIsSentOnce(t *testing.T) {
	w := extrasWorld(t)
	jpeg := base64.StdEncoding.EncodeToString([]byte{0xff, 0xd8, 0xff, 0xe0})
	in := app.AlbumRequest{Files: []app.FileSendRequest{{Data: jpeg, Name: "a.jpg", As: "photo"}, {Data: jpeg, Name: "b.jpg", As: "photo"}},
		Caption: "two photos", IdempotencyKey: "album"}
	res, err := w.svc.AlbumSend(ctx, sender, "U1", "user:502", in)
	if err != nil || res.State != app.ActionDone || len(res.MessageIDs) != 2 {
		t.Fatalf("album: %+v %v", res, err)
	}
	got := w.eng.LastAlbum
	if len(got) != 2 || got[0].Caption != "two photos" || got[1].Caption != "" || !got[0].Photo || got[1].Name != "b.jpg" {
		t.Errorf("the engine got %+v", got)
	}
	if again, err := w.svc.AlbumSend(ctx, sender, "U1", "user:502", in); err != nil || !again.Repeated || w.eng.Calls["album:user:502"] != 1 {
		t.Errorf("the same key again: %+v %v", again, err)
	}
	var input *app.InputError
	one := in
	one.Files = in.Files[:1]
	if _, err := w.svc.AlbumSend(ctx, sender, "U1", "user:502", one); !errors.As(err, &input) || input.Field != "files" {
		t.Errorf("one file: %v", err)
	}
	withCaption := in
	withCaption.Files = []app.FileSendRequest{{Data: jpeg, Name: "a.jpg", Caption: "own"}, {Data: jpeg, Name: "b.jpg"}}
	if _, err := w.svc.AlbumSend(ctx, sender, "U1", "user:502", withCaption); !errors.As(err, &input) || !strings.HasPrefix(input.Field, "files") {
		t.Errorf("a caption on one file: %v", err)
	}
}

// Telegram's own word for a refusal goes in the log line.
func TestTheLogSaysWhyTelegramRefused(t *testing.T) {
	w := extrasWorld(t)
	log := logged(w)
	if _, err := w.svc.Transcribe(ctx, reader, "U1", "user:501", 10); app.Code(err) != "rejected" {
		t.Fatalf("a message that is no voice note: %v", err)
	}
	if !strings.Contains(log.String(), "reason=MSG_VOICE_MISSING") {
		t.Errorf("the log:\n%s", log.String())
	}
}

// The files of an album go up three at a time and keep their order.
func TestAnAlbumUploadsItsFilesThreeAtATime(t *testing.T) {
	w := extrasWorld(t)
	w.eng.SlowUpload = 30 * time.Millisecond
	var files []app.FileSendRequest
	for _, n := range "abcdefg" {
		files = append(files, app.FileSendRequest{Data: base64.StdEncoding.EncodeToString([]byte{byte(n)}), Name: string(n) + ".txt"})
	}
	if _, err := w.svc.AlbumSend(ctx, sender, "U1", "user:502", app.AlbumRequest{Files: files}); err != nil {
		t.Fatal(err)
	}
	names := ""
	for _, f := range w.eng.LastAlbum {
		names += string(f.Data)
	}
	if names != "abcdefg" || w.eng.MaxUploads != 3 {
		t.Errorf("order %q, %d uploads at once, want abcdefg and 3", names, w.eng.MaxUploads)
	}
}

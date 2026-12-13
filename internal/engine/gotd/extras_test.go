package gotd_test

import (
	"errors"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
)

func TestFileLimitsFollowTheAccount(t *testing.T) {
	for premium, want := range map[bool]engine.FileLimits{
		false: {Upload: engine.MaxUpload, Download: engine.MaxDownload},
		true:  {Upload: engine.MaxPremiumUpload, Download: engine.MaxDownload, Premium: true},
	} {
		l, srv := listedLane(t)
		srv.SetPremium(premium)
		for range 3 {
			if got, err := l.Engine.FileLimits(ctx, t1); err != nil || got != want {
				t.Fatalf("premium %v: %+v %v", premium, got, err)
			}
		}
		// What the account is changes rarely: it is asked once in a while.
		if n := srv.Calls()["get_self"]; n != 1 {
			t.Errorf("Telegram was asked %d times, want once", n)
		}
	}
}

func texts(ms []engine.ChatMessage) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Text)
	}
	return out
}

func TestMessagesArePinnedAndListed(t *testing.T) {
	l, srv := listedLane(t)
	a, b := srv.Say(502, "first"), srv.Say(502, "second")
	for _, id := range []int{a, b} {
		if err := l.Engine.Pin(ctx, t1, "user:502", id, false); err != nil {
			t.Fatal(err)
		}
	}
	pinned, err := l.Engine.Pinned(ctx, t1, "user:502")
	if err != nil || len(pinned) != 2 || pinned[0].ID != b || pinned[1].ID != a {
		t.Fatalf("pinned: %v %v", texts(pinned), err)
	}
	if err := l.Engine.Pin(ctx, t1, "user:502", a, true); err != nil {
		t.Fatal(err)
	}
	if pinned, _ := l.Engine.Pinned(ctx, t1, "user:502"); len(pinned) != 1 || pinned[0].ID != b {
		t.Errorf("after unpinning the first: %v", texts(pinned))
	}
	if err := l.Engine.Pin(ctx, t1, "chat:999", a, false); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a chat off the list: %v", err)
	}
}

func TestAMessageIsReadWithWhatSurroundsIt(t *testing.T) {
	l, srv := listedLane(t)
	srv.GiveHistory(501, 20)
	page, err := shown(l.Engine.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{Limit: 20}))
	if err != nil || len(page) != 20 {
		t.Fatal(len(page), err)
	}
	around, link, err := l.Engine.Around(ctx, t1, "user:501", page[10].ID, 3)
	if err != nil || len(around) != 7 || around[0].ID != page[7].ID || around[3].ID != page[10].ID || around[6].ID != page[13].ID {
		t.Fatalf("around the eleventh: %v %v", texts(around), err)
	}
	if link != "" {
		t.Errorf("a private chat has no link, got %q", link)
	}
	if first, _, err := l.Engine.Around(ctx, t1, "user:501", page[0].ID, 3); err != nil || len(first) != 4 || first[0].ID != page[0].ID {
		t.Errorf("around the oldest: %v %v", texts(first), err)
	}
	// A supergroup's message has a link.
	id := srv.GroupSays(701, "linked", false)
	msgs, link, err := l.Engine.Around(ctx, t1, "channel:701", id, 1)
	if err != nil || link == "" || len(msgs) == 0 || msgs[len(msgs)-1].Text != "linked" {
		t.Errorf("in the supergroup: %v %q %v", texts(msgs), link, err)
	}
}

func TestAWaitOnAllChatsKeepsToTheChatsItMayRead(t *testing.T) {
	l, srv := listedLane(t)
	run, err := l.Start(ctx, t1, gotd.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Stop()
	keep := func(id string) bool { return id == "user:501" || id == "channel:701" }
	go func() {
		time.Sleep(100 * time.Millisecond)
		srv.PersonWrites(502, "not for this wait")
		srv.OwnWrites(501, "the account's own, from another device")
		time.Sleep(100 * time.Millisecond)
		srv.PersonWrites(501, "for this wait")
	}()
	began := time.Now()
	found, err := l.Engine.WaitAny(ctx, t1, keep, 5*time.Second)
	if err != nil || len(found) != 1 || found[0].Chat != "user:501" || found[0].Text != "for this wait" || found[0].ChatTitle != "Alice" || found[0].From != "Alice" {
		t.Fatalf("wait: %+v %v", found, err)
	}
	if time.Since(began) > 2*time.Second {
		t.Errorf("the wait took %s", time.Since(began))
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		srv.GroupWrites(701, "in the group")
	}()
	if found, err := l.Engine.WaitAny(ctx, t1, keep, 5*time.Second); err != nil || len(found) != 1 || found[0].Chat != "channel:701" {
		t.Errorf("a supergroup's message: %+v %v", found, err)
	}
	began = time.Now()
	if found, err := l.Engine.WaitAny(ctx, t1, keep, 200*time.Millisecond); err != nil || len(found) != 0 || time.Since(began) < 200*time.Millisecond {
		t.Errorf("a quiet wait: %+v %v after %s", found, err, time.Since(began))
	}
}

func TestAPollIsSentReadAndVotedOn(t *testing.T) {
	l, srv := listedLane(t)
	id, err := l.Engine.SendPoll(ctx, t1, "chat:601", 800, engine.OutPoll{Question: "Lunch?", Options: []string{"pizza", "soup"}}, engine.SendOptions{})
	if err != nil || id == 0 || !srv.SentUnder(800) {
		t.Fatalf("send: %d %v", id, err)
	}
	if _, err := l.Engine.SendPoll(ctx, t1, "chat:601", 800, engine.OutPoll{Question: "Lunch?", Options: []string{"pizza", "soup"}}, engine.SendOptions{}); !errors.Is(err, engine.ErrDuplicateSend) {
		t.Errorf("the same identifier again: %v", err)
	}
	if err := l.Engine.Vote(ctx, t1, "chat:601", id, []int{1}); err != nil {
		t.Fatal(err)
	}
	page, err := shown(l.Engine.ChatHistory(ctx, t1, "chat:601", engine.HistoryQuery{Limit: 1}))
	if err != nil || len(page) != 1 || page[0].Poll == nil {
		t.Fatalf("read: %+v %v", page, err)
	}
	p := page[0].Poll
	if p.Question != "Lunch?" || len(p.Options) != 2 || p.Options[1].Text != "soup" || !p.Options[1].Chosen || p.Options[1].Voters != 1 || p.Voters != 1 || page[0].Media != "poll" {
		t.Errorf("the poll: %+v", p)
	}
	if err := l.Engine.Vote(ctx, t1, "chat:601", id, nil); err != nil {
		t.Fatal(err)
	}
	if page, _ := shown(l.Engine.ChatHistory(ctx, t1, "chat:601", engine.HistoryQuery{Limit: 1})); page[0].Poll.Options[1].Chosen || page[0].Poll.Voters != 0 {
		t.Errorf("after taking the vote back: %+v", page[0].Poll)
	}
	for name, opts := range map[string][]int{"an answer that is not there": {5}, "two answers of a single choice": {0, 1}} {
		if err := l.Engine.Vote(ctx, t1, "chat:601", id, opts); !errors.Is(err, engine.ErrRejected) {
			t.Errorf("%s: %v", name, err)
		}
	}
	quiz, err := l.Engine.SendPoll(ctx, t1, "chat:601", 801, engine.OutPoll{Question: "2+2?", Options: []string{"3", "4"}, Quiz: true, Correct: 1}, engine.SendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if q := srv.PollOf(quiz); !q.Poll.Quiz || len(q.CorrectAnswers) != 1 || q.CorrectAnswers[0] != 1 {
		t.Errorf("the quiz went out as %+v", q)
	}
}

func TestAChatIsArchivedMutedPinnedAndLeft(t *testing.T) {
	l, srv := listedLane(t)
	list := func() map[string]engine.Chat {
		page, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{Archived: true})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]engine.Chat{}
		for _, c := range page.Chats {
			out[c.ID] = c
		}
		return out
	}
	until := srv.Now().Add(8 * time.Hour).Truncate(time.Second)
	steps := []struct {
		op    string
		until time.Time
		check func(engine.Chat) bool
	}{
		{engine.Archive, time.Time{}, func(c engine.Chat) bool { return c.Archived }},
		{engine.Unarchive, time.Time{}, func(c engine.Chat) bool { return !c.Archived }},
		{engine.Mute, until, func(c engine.Chat) bool { return c.MutedUntil.Equal(until) }},
		{engine.Mute, time.Time{}, func(c engine.Chat) bool { return c.MutedUntil.Year() > 2030 }},
		{engine.Unmute, time.Time{}, func(c engine.Chat) bool { return c.MutedUntil.IsZero() }},
		{engine.PinChat, time.Time{}, func(c engine.Chat) bool { return c.Pinned }},
		{engine.UnpinChat, time.Time{}, func(c engine.Chat) bool { return !c.Pinned }},
	}
	for _, s := range steps {
		if err := l.Engine.Organize(ctx, t1, "user:502", s.op, s.until); err != nil {
			t.Fatalf("%s: %v", s.op, err)
		}
		if got := list()["user:502"]; !s.check(got) {
			t.Errorf("after %s: %+v", s.op, got)
		}
		if got := srv.DialogState("user:502"); !s.check(got) {
			t.Errorf("after %s Telegram has %+v", s.op, got)
		}
	}
	for _, id := range []string{"channel:701", "chat:601"} {
		if err := l.Engine.Organize(ctx, t1, id, engine.Leave, time.Time{}); err != nil {
			t.Fatalf("leave %s: %v", id, err)
		}
		if _, still := list()[id]; still {
			t.Errorf("%s is still in the list after leaving", id)
		}
	}
	if err := l.Engine.Organize(ctx, t1, "user:502", "explode", time.Time{}); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("an unknown step: %v", err)
	}
}

func TestAVoiceNoteIsTranscribed(t *testing.T) {
	l, srv := listedLane(t)
	voice := srv.GiveVoice(502, "hello from a voice note")
	text, pending, err := l.Engine.Transcribe(ctx, t1, "user:502", voice)
	if err != nil || !pending {
		t.Fatalf("first answer: %q %v %v", text, pending, err)
	}
	text, pending, err = l.Engine.Transcribe(ctx, t1, "user:502", voice)
	if err != nil || pending || text != "hello from a voice note" {
		t.Fatalf("second answer: %q %v %v", text, pending, err)
	}
	if _, _, err := l.Engine.Transcribe(ctx, t1, "user:502", srv.Say(502, "plain text")); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("a text message: %v", err)
	}
	srv.SetTranscriptionTrials(0)
	if _, _, err := l.Engine.Transcribe(ctx, t1, "user:502", srv.GiveVoice(502, "again")); !errors.Is(err, engine.ErrDenied) {
		t.Errorf("without Premium or trials left: %v", err)
	}
}

func TestAnAlbumIsSentOnce(t *testing.T) {
	l, srv := listedLane(t)
	one, two := outFile("a.jpg", "image/jpeg", []byte("photo one")), outFile("b.jpg", "image/jpeg", []byte("photo two"))
	one.Kind, two.Kind = engine.AsPhoto, engine.AsPhoto
	doc := outFile("c.pdf", "application/pdf", []byte("%PDF"))
	ups := []engine.Upload{uploadOf(t, l, "chat:601", one), uploadOf(t, l, "chat:601", two)}
	ids, err := l.Engine.SendAlbum(ctx, t1, "chat:601", 900, ups, "the album", engine.SendOptions{})
	if err != nil || len(ids) != 2 || ids[0] == 0 || ids[1] == 0 {
		t.Fatalf("album: %v %v", ids, err)
	}
	a, b := srv.FileOf(ids[0]), srv.FileOf(ids[1])
	if string(a.Data) != "photo one" || string(b.Data) != "photo two" || !a.Photo || a.Caption != "the album" || b.Caption != "" {
		t.Errorf("the album: %+v / %+v", a, b)
	}
	if !srv.SentUnder(900) || !srv.SentUnder(901) || srv.GroupOf(ids[0]) == 0 || srv.GroupOf(ids[0]) != srv.GroupOf(ids[1]) {
		t.Error("not one album under the stored identifiers")
	}
	if _, err := l.Engine.SendAlbum(ctx, t1, "chat:601", 900, ups, "the album", engine.SendOptions{}); !errors.Is(err, engine.ErrDuplicateSend) {
		t.Errorf("the same identifiers again: %v", err)
	}
	ups = []engine.Upload{uploadOf(t, l, "chat:601", doc), uploadOf(t, l, "chat:601", doc)}
	docs, err := l.Engine.SendAlbum(ctx, t1, "chat:601", 910, ups, "", engine.SendOptions{ReplyTo: srv.Say(601, "send them")})
	if err != nil || len(docs) != 2 || srv.FileOf(docs[1]).Name != "c.pdf" || srv.ReplyOf(docs[0]) == 0 {
		t.Errorf("an album of files as a reply: %v %v", docs, err)
	}
}

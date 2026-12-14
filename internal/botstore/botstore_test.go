package botstore_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

var (
	ctx = context.Background()
	bot = engine.Account{Tenant: "home", User: "mybot"}
)

func open(t *testing.T) (*botstore.Store, *sqlite.DB, *time.Time) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "b.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	return botstore.New(db, func() time.Time { return now }), db, &now
}

func msg(id int, at time.Time, text string) engine.ChatMessage {
	return engine.ChatMessage{ID: id, Date: at, Text: text, From: "Sam", FromID: "user:42"}
}

func TestTheStoreKeepsPagesEditsAndDeletes(t *testing.T) {
	s, _, now := open(t)
	var in []botstore.Incoming
	for i := 1; i <= 150; i++ {
		in = append(in, botstore.Incoming{Chat: "user:42", Kind: "user", Title: "Sam", Msg: msg(i, now.Add(time.Duration(i-150)*time.Minute), "m")})
	}
	if err := s.Keep(ctx, bot, in); err != nil {
		t.Fatal(err)
	}
	page, err := shown(s.ChatHistory(ctx, bot, "user:42", engine.HistoryQuery{Limit: 20}))
	if err != nil || len(page) != 20 || page[0].ID != 131 || page[19].ID != 150 || page[0].FromID != "user:42" {
		t.Fatalf("newest page: %d %v", len(page), err)
	}
	older, _ := shown(s.ChatHistory(ctx, bot, "user:42", engine.HistoryQuery{BeforeID: 131, Limit: 20}))
	if len(older) != 20 || older[19].ID != 130 {
		t.Errorf("older page: %d", len(older))
	}
	newer, _ := shown(s.ChatHistory(ctx, bot, "user:42", engine.HistoryQuery{AfterID: 140, Limit: 5}))
	if len(newer) != 5 || newer[0].ID != 141 {
		t.Errorf("newer page: %+v", newer)
	}
	dated, _ := shown(s.ChatHistory(ctx, bot, "user:42", engine.HistoryQuery{BeforeDate: now.Add(-100 * time.Minute), Limit: 100}))
	if len(dated) == 0 || dated[len(dated)-1].ID != 49 {
		t.Errorf("before a date: last %d", dated[len(dated)-1].ID)
	}
	// An edit replaces the text; a delete hides the message.
	edited := msg(150, *now, "changed")
	edited.Edited = *now
	if err := s.Keep(ctx, bot, []botstore.Incoming{{Chat: "user:42", Msg: edited}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, bot, "", []int{149}); err != nil {
		t.Fatal(err)
	}
	last, _ := shown(s.ChatHistory(ctx, bot, "user:42", engine.HistoryQuery{Limit: 2}))
	if len(last) != 2 || last[1].Text != "changed" || last[0].ID != 148 {
		t.Errorf("after edit and delete: %+v", last)
	}
	// The chat list and coverage.
	page2, _ := s.Chats(ctx, bot, engine.ChatQuery{})
	if len(page2.Chats) != 1 || page2.Chats[0].ID != "user:42" || page2.Chats[0].Title != "Sam" {
		t.Errorf("chats: %+v", page2.Chats)
	}
	if since, ok, _ := s.KeptSince(ctx, bot, "user:42"); !ok || !since.Equal(*now) {
		t.Errorf("kept since: %v %v", since, ok)
	}
	if _, err := shown(s.ChatHistory(ctx, bot, "user:7", engine.HistoryQuery{})); err == nil {
		t.Error("a chat the bot never saw")
	}
}

func TestAWaitReturnsWhatArrives(t *testing.T) {
	s, _, now := open(t)
	s.Keep(ctx, bot, []botstore.Incoming{{Chat: "user:42", Msg: msg(1, *now, "first")}})
	done := make(chan []engine.ChatMessage, 1)
	go func() {
		ms, _, _ := s.WaitMessages(ctx, bot, "user:42", 0, 5*time.Second)
		done <- ms
	}()
	time.Sleep(200 * time.Millisecond)
	s.Keep(ctx, bot, []botstore.Incoming{{Chat: "user:42", Msg: msg(2, *now, "second")}})
	select {
	case ms := <-done:
		if len(ms) != 1 || ms[0].Text != "second" {
			t.Errorf("waited for: %+v", ms)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("the wait did not end")
	}
	if ms, newest, _ := s.WaitMessages(ctx, bot, "user:42", 2, 10*time.Millisecond); len(ms) != 0 || newest != 2 {
		t.Errorf("nothing new: %+v %d", ms, newest)
	}
}

func TestTheOwnerIsThePairedPerson(t *testing.T) {
	s, db, _ := open(t)
	if _, ok, _ := s.Owner(ctx, bot); ok {
		t.Error("an owner before pairing")
	}
	db.Exec(`INSERT INTO bot_owner (tenant, account, owner_id, paired_at) VALUES ('home', 'mybot', 42, 1)`)
	if o, ok, _ := s.Owner(ctx, bot); !ok || o != "user:42" {
		t.Errorf("owner: %q %v", o, ok)
	}
}

// A bot's own write is put on record after Telegram has answered. Its deletion
// or a later edit can be on record before.
func TestALateWriteUndoesNothing(t *testing.T) {
	s, _, now := open(t)
	keep := func(id int, text string, edited time.Time) {
		m := msg(id, *now, text)
		m.Edited = edited
		if err := s.Keep(ctx, bot, []botstore.Incoming{{Chat: "user:42", Msg: m}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Delete(ctx, bot, "", []int{1}); err != nil {
		t.Fatal(err)
	}
	keep(1, "gone already", time.Time{})
	keep(2, "second edit", now.Add(2*time.Minute))
	keep(2, "first edit", now.Add(time.Minute))
	ms, err := shown(s.ChatHistory(ctx, bot, "user:42", engine.HistoryQuery{}))
	if err != nil || len(ms) != 1 || ms[0].Text != "second edit" {
		t.Errorf("%+v %v", ms, err)
	}
}

// shown are the messages of a page.
func shown(p engine.HistoryPage, err error) ([]engine.ChatMessage, error) { return p.Messages, err }

func TestAPressEndsAWaitForPressesAtOnce(t *testing.T) {
	s, _, now := open(t)
	got := make(chan []botstore.Press, 1)
	go func() {
		ps, _ := s.Presses(ctx, bot, "user:42", 0, 5*time.Second)
		got <- ps
	}()
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	if err := s.KeepPress(ctx, bot, botstore.Press{Chat: "user:42", Message: 1, FromID: "user:42", Data: "x", At: *now, Once: "p1"}); err != nil {
		t.Fatal(err)
	}
	select {
	case ps := <-got:
		if len(ps) != 1 || time.Since(start) > 50*time.Millisecond {
			t.Fatalf("%d presses after %v", len(ps), time.Since(start))
		}
	case <-time.After(time.Second):
		t.Fatal("the wait did not end")
	}
}

func TestQuestionSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "questions.db")
	reopen := func() *sqlite.DB {
		db, err := sqlite.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	db := reopen()
	store := botstore.New(db, time.Now)
	q := botstore.Question{Bot: bot, Message: 14, Owner: "user:42", Caller: "hook", Credential: "first", Key: "request", Expires: time.Now().Add(time.Minute)}
	if err := store.OpenQuestion(ctx, q, []string{"Allow once", "Deny"}, true); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = reopen()
	defer db.Close()
	store = botstore.New(db, time.Now)
	other := q
	other.Credential = "second"
	if err := store.CancelQuestion(ctx, other); err != nil {
		t.Fatal(err)
	}
	press := &botstore.Press{Chat: q.Owner, FromID: q.Owner, Message: q.Message, Data: botstore.QuestionPrefix + "1"}
	if err := store.Apply(ctx, bot, []botstore.Item{{Press: press}}); err != nil || press.Closed {
		t.Fatal("first press", err)
	}
	press.Data = botstore.QuestionPrefix + "0"
	if err := store.Apply(ctx, bot, []botstore.Item{{Press: press}}); err != nil || !press.Closed {
		t.Fatal("second press", err)
	}
	got, err := store.Question(ctx, q)
	if err != nil || got.Choice != "Deny" || got.State != "answered" {
		t.Fatalf("%+v %v", got, err)
	}
}

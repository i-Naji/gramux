package caps_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

var ctx = context.Background()

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func store(t *testing.T) (*caps.Store, *clock) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "caps.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	c := &clock{t: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)}
	return caps.New(db, c.now), c
}

func send(caller, target string) caps.Spend {
	return caps.Spend{Tenant: "T", Account: "qr", Caller: caller, Class: caps.Message, Target: target}
}

func TestAnHourlyCapFreesUpAsTheHourMovesOn(t *testing.T) {
	s, c := store(t)
	account := caps.Limits{PerHour: 2}
	for i := range 2 {
		if _, err := s.Reserve(ctx, send("a", "chat:1"), account, caps.Limits{}); err != nil {
			t.Fatal(i, err)
		}
		c.t = c.t.Add(10 * time.Minute)
	}
	_, err := s.Reserve(ctx, send("b", "chat:1"), account, caps.Limits{})
	var x *caps.Exceeded
	if !errors.As(err, &x) || x.Cap != "messages_per_hour" || x.Of != "account qr" || !x.ResetAt.Equal(time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("third in the hour: %v", err)
	}
	// A write that was not made gives its place back.
	c.t = c.t.Add(41 * time.Minute)
	release, err := s.Reserve(ctx, send("b", "chat:1"), account, caps.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	release()
	if _, err := s.Reserve(ctx, send("b", "chat:1"), account, caps.Limits{}); err != nil {
		t.Errorf("after a released place: %v", err)
	}
}

func TestNewRecipientsAndAccessCapsAreCountedApart(t *testing.T) {
	s, c := store(t)
	account := caps.Limits{NewPerDay: 1}
	if _, err := s.Reserve(ctx, send("a", "user:1"), account, caps.Limits{}); err != nil {
		t.Fatal(err)
	}
	// The same person again is not new; a group is never new.
	for _, target := range []string{"user:1", "chat:5", "channel:6"} {
		if _, err := s.Reserve(ctx, send("a", target), account, caps.Limits{}); err != nil {
			t.Errorf("%s: %v", target, err)
		}
	}
	// The account's own chat is never new.
	own := send("a", "user:500")
	own.Known = true
	if _, err := s.Reserve(ctx, own, account, caps.Limits{}); err != nil {
		t.Errorf("the account's own chat: %v", err)
	}
	var x *caps.Exceeded
	if _, err := s.Reserve(ctx, send("a", "user:2"), account, caps.Limits{}); !errors.As(err, &x) || x.Cap != "new_recipients_per_day" {
		t.Errorf("a second new person: %v", err)
	}
	// An access's cap counts only its own writes.
	access := caps.Limits{PerDay: 1}
	if _, err := s.Reserve(ctx, send("b", "chat:5"), caps.Limits{}, access); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reserve(ctx, send("b", "chat:5"), caps.Limits{}, access); !errors.As(err, &x) || x.Of != "access b" {
		t.Errorf("access cap: %v", err)
	}
	// Deletions count by message.
	del := caps.Spend{Tenant: "T", Account: "qr", Caller: "a", Class: caps.Delete, Target: "chat:5", Count: 3}
	if _, err := s.Reserve(ctx, del, caps.Limits{Deletes: 4}, caps.Limits{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Reserve(ctx, del, caps.Limits{Deletes: 4}, caps.Limits{}); !errors.As(err, &x) || x.Cap != "deletes_per_day" {
		t.Errorf("deletions: %v", err)
	}
	uses, err := s.Report(ctx, "T", "qr", "a", caps.Limits{PerDay: 10, Deletes: 4}, caps.Limits{})
	if err != nil || len(uses) != 2 || uses[0].Used != 6 || uses[0].Left != 4 || uses[1].Used != 3 {
		t.Errorf("report: %+v %v", uses, err)
	}
	// A day later the places are free again.
	c.t = c.t.Add(25 * time.Hour)
	if _, err := s.Reserve(ctx, send("a", "user:3"), account, caps.Limits{}); err != nil {
		t.Errorf("the next day: %v", err)
	}
}

// A new recipient is a person. Whichever write to them fails, they stay
// counted while another is open or has arrived.
func TestTheChargeOfANewPersonStaysWithThem(t *testing.T) {
	account := caps.Limits{NewPerDay: 1}
	other := func(s *caps.Store) bool {
		release, err := s.Reserve(ctx, send("a", "user:2"), account, caps.Limits{})
		if err == nil {
			release()
		}
		return err == nil
	}
	reserve := func(s *caps.Store) func() {
		t.Helper()
		release, err := s.Reserve(ctx, send("a", "user:1"), account, caps.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return release
	}
	s, _ := store(t)
	first, second := reserve(s), reserve(s)
	first()
	if other(s) {
		t.Error("a second new person, while a message to the first is open")
	}
	second()
	if !other(s) {
		t.Error("no new person, though nothing was sent to any")
	}
	s, c := store(t)
	first, second = reserve(s), reserve(s)
	if err := s.Arrived(ctx, send("a", "user:1")); err != nil {
		t.Fatal(err)
	}
	second()
	if other(s) {
		t.Error("a second new person, though one was written to")
	}
	// They are no new person for 30 days, also if their first write goes.
	first()
	c.t = c.t.Add(29 * 24 * time.Hour)
	if !other(s) {
		t.Fatal("the cap did not free up")
	}
	reserve(s)
	if !other(s) {
		t.Error("someone known was counted as new")
	}
}

func TestAnActionIsCountedOnceHoweverOftenItIsTakenUp(t *testing.T) {
	s, _ := store(t)
	sp := send("a", "user:1")
	sp.Action = "x"
	limit := caps.Limits{PerDay: 1}
	if _, err := s.Reserve(ctx, sp, limit, caps.Limits{}); err != nil {
		t.Fatal(err)
	}
	release, err := s.Reserve(ctx, sp, limit, caps.Limits{})
	if err != nil {
		t.Fatalf("taken up again: %v", err)
	}
	if _, err := s.Reserve(ctx, send("a", "user:1"), limit, caps.Limits{}); err == nil {
		t.Error("another one passed the cap")
	}
	release()
	if _, err := s.Reserve(ctx, send("a", "user:1"), limit, caps.Limits{}); err != nil {
		t.Errorf("after it was refused: %v", err)
	}
}

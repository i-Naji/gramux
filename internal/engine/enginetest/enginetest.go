// Package enginetest is the contract every engine must satisfy on the pinned
// fixture. The fake engine and the real adapter run the same checks.
package enginetest

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/fixture"
)

// Opener returns an engine in the fixture's initial state.
type Opener func(t *testing.T, f *fixture.Fixture) engine.Research

var (
	ctx = context.Background()
	t1  = engine.Account{Tenant: "T1", User: "U1"}
	t2  = engine.Account{Tenant: "T2", User: "U2"}
)

func ids(ms []engine.Message) []int {
	out := make([]int, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.Ref.ID)
	}
	return out
}

func find(ms []engine.Message, id int) engine.Message {
	for _, m := range ms {
		if m.Ref.ID == id {
			return m
		}
	}
	return engine.Message{}
}

// Run executes the contract checks. fixturePath locates testdata/fixture.json.
func Run(t *testing.T, fixturePath string, open Opener) {
	start := func(t *testing.T, a engine.Account, peers ...string) engine.Research {
		t.Helper()
		f, err := fixture.Load(fixturePath)
		if err != nil {
			t.Fatal(err)
		}
		e := open(t, f)
		for _, p := range peers {
			if _, err := e.Resolve(ctx, a, p); err != nil {
				t.Fatalf("resolve %s: %v", p, err)
			}
		}
		return e
	}
	page := func(t *testing.T, e engine.Research, a engine.Account, peer string, c engine.Cursor) engine.Page {
		t.Helper()
		p, err := e.History(ctx, a, peer, c)
		if err != nil {
			t.Fatalf("history %s %q: %v", peer, c, err)
		}
		return p
	}

	t.Run("history follows the listed batches and then ends", func(t *testing.T) {
		e := start(t, t1, "A")
		var cur engine.Cursor
		for i, want := range [][]int{{105, 104}, {104, 103, 102}, {102, 101, 100}} {
			p := page(t, e, t1, "A", cur)
			if !reflect.DeepEqual(ids(p.Messages), want) || p.End {
				t.Fatalf("batch %d = %v end=%v, want %v", i+1, ids(p.Messages), p.End, want)
			}
			cur = p.Next
		}
		if p := page(t, e, t1, "A", cur); !p.End || len(p.Messages) != 0 {
			t.Fatalf("after the last batch: %v end=%v", ids(p.Messages), p.End)
		}
	})

	t.Run("a cursor is valid only for its own account and peer", func(t *testing.T) {
		e := start(t, t1, "A", "B")
		if _, err := e.Resolve(ctx, t2, "A"); err != nil {
			t.Fatal(err)
		}
		cur := page(t, e, t1, "A", "").Next
		for name, call := range map[string]func() (engine.Page, error){
			"other peer":    func() (engine.Page, error) { return e.History(ctx, t1, "B", cur) },
			"other account": func() (engine.Page, error) { return e.History(ctx, t2, "A", cur) },
			"garbage":       func() (engine.Page, error) { return e.History(ctx, t1, "A", "garbage") },
		} {
			if _, err := call(); !errors.Is(err, engine.ErrUnknownCursor) {
				t.Errorf("%s: err = %v, want ErrUnknownCursor", name, err)
			}
		}
	})

	t.Run("a source awaiting approval cannot be read", func(t *testing.T) {
		e := start(t, t1, "C")
		if _, err := e.History(ctx, t1, "C", ""); !errors.Is(err, engine.ErrDenied) {
			t.Errorf("history: %v", err)
		}
		if _, err := e.Search(ctx, t1, "C", "stable"); !errors.Is(err, engine.ErrDenied) {
			t.Errorf("search: %v", err)
		}
		if _, err := e.Link(ctx, t1, engine.MsgRef{Peer: "C", ID: 301}); !errors.Is(err, engine.ErrDenied) {
			t.Errorf("link: %v", err)
		}
	})

	t.Run("membership and join return typed outcomes", func(t *testing.T) {
		e := start(t, t1, "A", "B", "C")
		member := func(peer string) engine.Membership {
			m, err := e.Membership(ctx, t1, peer)
			if err != nil {
				t.Fatalf("membership %s: %v", peer, err)
			}
			return m
		}
		join := func(peer string) engine.JoinOutcome {
			o, err := e.Join(ctx, t1, peer)
			if err != nil {
				t.Fatalf("join %s: %v", peer, err)
			}
			return o
		}
		if member("A") != engine.NotMember || member("B") != engine.Member || member("C") != engine.NotMember {
			t.Fatal("initial membership differs from the fixture")
		}
		if join("A") != engine.Joined || member("A") != engine.Member {
			t.Error("A: want joined, then member")
		}
		if join("C") != engine.Requested || member("C") != engine.Pending {
			t.Error("C: want requested, then pending")
		}
		if join("B") != engine.AlreadyMember {
			t.Error("B: want already a member")
		}
		if join("C") != engine.Requested {
			t.Error("C: a second join must report the request still pending")
		}
	})

	t.Run("server search returns listed hits and does not normalize", func(t *testing.T) {
		e := start(t, t1, "A", "B")
		hits, err := e.Search(ctx, t1, "A", "stable")
		if err != nil || !reflect.DeepEqual(ids(hits), []int{103, 101}) {
			t.Errorf("A stable = %v %v", ids(hits), err)
		}
		hits, err = e.Search(ctx, t1, "B", "beta")
		if err != nil || !reflect.DeepEqual(ids(hits), []int{202}) {
			t.Errorf("B beta = %v %v", ids(hits), err)
		}
		hits, err = e.Search(ctx, t1, "B", "پایدار")
		if err != nil || len(hits) != 0 {
			t.Errorf("B Persian form = %v %v, want none", ids(hits), err)
		}
	})

	t.Run("the same peer and ID in another account is another record", func(t *testing.T) {
		e := start(t, t1, "A")
		if _, err := e.Resolve(ctx, t2, "A"); err != nil {
			t.Fatal(err)
		}
		mine := find(page(t, e, t1, "A", page(t, e, t1, "A", page(t, e, t1, "A", "").Next).Next).Messages, 101)
		theirs := find(page(t, e, t2, "A", "").Messages, 101)
		if mine.Text != "Aria 2.1 stable release. Fixed export timestamps." || theirs.Text != "T2-ONLY 7.0 stable" {
			t.Fatalf("T1 %q, T2 %q", mine.Text, theirs.Text)
		}
		if _, err := e.Resolve(ctx, t2, "B"); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("T2 resolving T1's private source: %v", err)
		}
	})

	t.Run("links come only from Link and belong to the account", func(t *testing.T) {
		e := start(t, t1, "A")
		if _, err := e.Resolve(ctx, t2, "A"); err != nil {
			t.Fatal(err)
		}
		if m := page(t, e, t1, "A", "").Messages[0]; m.Link != "" {
			t.Errorf("history carried a link: %q", m.Link)
		}
		ref := engine.MsgRef{Peer: "A", ID: 101}
		l1, err1 := e.Link(ctx, t1, ref)
		l2, err2 := e.Link(ctx, t2, ref)
		if err1 != nil || err2 != nil || l1 != "fixture://T1/U1/A/101" || l2 != "fixture://T2/U2/A/101" {
			t.Errorf("links %q %q, errs %v %v", l1, l2, err1, err2)
		}
	})

	t.Run("date, author, visibility, forward origin and reply are mapped", func(t *testing.T) {
		e := start(t, t1, "A", "B")
		first := page(t, e, t1, "B", "")
		second := page(t, e, t1, "B", first.Next)
		m204, m201 := find(first.Messages, 204), find(second.Messages, 201)
		if m204.ReplyTo != 201 || m204.Author != "author-B" || m204.Public {
			t.Errorf("B/204 = %+v", m204)
		}
		if want := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC); !m204.Date.Equal(want) {
			t.Errorf("B/204 date = %v", m204.Date)
		}
		if m201.Forward == nil || *m201.Forward != (engine.MsgRef{Peer: "A", ID: 101}) {
			t.Errorf("B/201 forward = %v, want A/101", m201.Forward)
		}
		if a := page(t, e, t1, "A", "").Messages[0]; !a.Public {
			t.Errorf("A/%d not marked public", a.Ref.ID)
		}
	})

	t.Run("fetch by ID separates live records from missing ones", func(t *testing.T) {
		e := start(t, t1, "A", "C")
		found, gone, err := e.Fetch(ctx, t1, []engine.MsgRef{{Peer: "A", ID: 101}, {Peer: "A", ID: 999}})
		if err != nil || !reflect.DeepEqual(ids(found), []int{101}) || found[0].Text != "Aria 2.1 stable release. Fixed export timestamps." {
			t.Errorf("found %v err %v", found, err)
		}
		if !reflect.DeepEqual(gone, []engine.MsgRef{{Peer: "A", ID: 999}}) {
			t.Errorf("gone = %v", gone)
		}
		if _, _, err := e.Fetch(ctx, t1, []engine.MsgRef{{Peer: "C", ID: 301}}); !errors.Is(err, engine.ErrDenied) {
			t.Errorf("fetch from pending C: %v", err)
		}
	})

	t.Run("a send identifier never produces a second message", func(t *testing.T) {
		e := start(t, t1)
		id, err := e.Send(ctx, t1, 7301, "result")
		if err != nil || id <= 0 {
			t.Fatalf("send: %d %v", id, err)
		}
		if _, err := e.Send(ctx, t1, 7301, "result"); !errors.Is(err, engine.ErrDuplicateSend) {
			t.Errorf("second send with the same identifier: %v", err)
		}
		other, err := e.Send(ctx, t1, 7302, "result")
		if err != nil || other == id {
			t.Errorf("a new identifier: %d %v", other, err)
		}
	})

	t.Run("an unknown reference does not resolve", func(t *testing.T) {
		e := start(t, t1)
		if _, err := e.Resolve(ctx, t1, "nope"); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("err = %v", err)
		}
	})
}

// RunHistory checks how a chat with at least five messages is paged.
func RunHistory(t *testing.T, r engine.ChatReader, a engine.Account, chat string) {
	read := func(q engine.HistoryQuery) (ids []int, page engine.HistoryPage) {
		t.Helper()
		page, err := r.ChatHistory(ctx, a, chat, q)
		if err != nil {
			t.Fatalf("%+v: %v", q, err)
		}
		for _, m := range page.Messages {
			ids = append(ids, m.ID)
		}
		return ids, page
	}
	all, _ := read(engine.HistoryQuery{Limit: 100})
	n := len(all)
	for name, c := range map[string]struct {
		q    engine.HistoryQuery
		want []int
		next int
	}{
		"the newest":                       {engine.HistoryQuery{Limit: 2}, all[n-2:], all[n-2]},
		"before one, the newest":           {engine.HistoryQuery{BeforeID: all[n-1], Limit: 2}, all[n-3 : n-1], all[n-3]},
		"after one, the oldest":            {engine.HistoryQuery{AfterID: all[0], Limit: 2}, all[1:3], all[2]},
		"between two, the newest of those": {engine.HistoryQuery{AfterID: all[0], BeforeID: all[n-1], Limit: 2}, all[n-3 : n-1], all[n-3]},
	} {
		if got, page := read(c.q); !reflect.DeepEqual(got, c.want) || page.Next != c.next || page.End {
			t.Errorf("%s: %v next %d end %v, want %v next %d", name, got, page.Next, page.End, c.want, c.next)
		}
	}
	for _, q := range []engine.HistoryQuery{{AfterID: all[n-1], Limit: 2}, {BeforeID: all[0], Limit: 2}} {
		if got, page := read(q); len(got) != 0 || !page.End {
			t.Errorf("%+v: %v end %v, want the end", q, got, page.End)
		}
	}
}

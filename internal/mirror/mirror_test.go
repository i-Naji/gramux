package mirror

import (
	"context"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

var (
	ctx = context.Background()
	t1  = engine.Account{Tenant: "T1", User: "U1"}
	t2  = engine.Account{Tenant: "T2", User: "U2"}
	day = time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
)

func open(t *testing.T) *Mirror {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db)
}

func msg(peer string, id int, text string) engine.Message {
	return engine.Message{Ref: engine.MsgRef{Peer: peer, ID: id}, Date: day, Text: text, Link: "l"}
}

func version(t *testing.T, m *Mirror, a engine.Account, peer string, id int) int {
	t.Helper()
	r, ok, err := m.Get(ctx, a, engine.MsgRef{Peer: peer, ID: id})
	if err != nil || !ok {
		t.Fatalf("get %s/%d: ok=%v err=%v", peer, id, ok, err)
	}
	return r.Version
}

func TestReplayingTheSameMessageLeavesOneVersion(t *testing.T) {
	m := open(t)
	for i := 0; i < 2; i++ {
		if err := m.Upsert(ctx, t1, msg("A", 101, "Aria 2.1 stable release.")); err != nil {
			t.Fatal(err)
		}
	}
	if v := version(t, m, t1, "A", 101); v != 1 {
		t.Fatalf("version = %d after a replay, want 1", v)
	}
}

func TestAnEditDeliveredTwiceCountsOnce(t *testing.T) {
	m := open(t)
	_ = m.Upsert(ctx, t1, msg("A", 103, "Cedar 4.0 marked stable in the announcement."))
	edit := msg("A", 103, "Cedar 4.0 beta, earlier label corrected")
	edit.Edited = day.Add(time.Hour)
	for i := 0; i < 2; i++ {
		_ = m.Upsert(ctx, t1, edit)
	}
	r, _, _ := m.Get(ctx, t1, engine.MsgRef{Peer: "A", ID: 103})
	if r.Version != 2 || r.Text != edit.Text {
		t.Fatalf("version=%d text=%q", r.Version, r.Text)
	}
}

func TestAReplayedOriginalDoesNotRevertALaterEdit(t *testing.T) {
	m := open(t)
	orig := msg("A", 103, "Cedar 4.0 marked stable in the announcement.")
	edit := msg("A", 103, "Cedar 4.0 beta, earlier label corrected")
	edit.Edited = day.Add(time.Hour)
	_ = m.Upsert(ctx, t1, orig)
	_ = m.Upsert(ctx, t1, edit)
	// gotd redelivers everything after the last checkpoint, oldest first.
	_ = m.Upsert(ctx, t1, orig)
	r, _, _ := m.Get(ctx, t1, engine.MsgRef{Peer: "A", ID: 103})
	if r.Version != 2 || r.Text != edit.Text {
		t.Fatalf("version=%d text=%q after replay", r.Version, r.Text)
	}
}

func TestADeletedMessageIsNeverServedOrResurrected(t *testing.T) {
	m := open(t)
	_ = m.Upsert(ctx, t1, msg("B", 203, "نرگس ۳.۰ پايدار منتشر شد."))
	for i := 0; i < 2; i++ {
		if err := m.Delete(ctx, t1, engine.MsgRef{Peer: "B", ID: 203}); err != nil {
			t.Fatal(err)
		}
	}
	_ = m.Upsert(ctx, t1, msg("B", 203, "نرگس ۳.۰ پايدار منتشر شد.")) // replay
	hits, _, err := m.Search(ctx, t1, "B", "پایدار")
	if err != nil || len(hits) != 0 {
		t.Fatalf("deleted message returned by search: %v %v", hits, err)
	}
	r, ok, _ := m.Get(ctx, t1, engine.MsgRef{Peer: "B", ID: 203})
	if !ok || !r.Deleted || r.Text != "" {
		t.Fatalf("tombstone = %+v ok=%v; the text must be gone", r, ok)
	}
}

func TestLocalSearchNormalizesWhereServerSearchDoesNot(t *testing.T) {
	m := open(t)
	_ = m.Upsert(ctx, t1, msg("B", 203, "نرگس ۳.۰ پايدار منتشر شد."))
	hits, _, _ := m.Search(ctx, t1, "B", "پایدار")
	if len(hits) != 1 || hits[0].Ref.ID != 203 {
		t.Fatalf("hits = %v", hits)
	}
	if hits[0].Text != "نرگس ۳.۰ پايدار منتشر شد." {
		t.Fatalf("stored text was normalized: %q", hits[0].Text)
	}
}

func TestSamePeerAndIDInTwoAccountsStaySeparate(t *testing.T) {
	m := open(t)
	_ = m.Upsert(ctx, t1, msg("A", 101, "Aria 2.1 stable release."))
	_ = m.Upsert(ctx, t2, msg("A", 101, "T2-ONLY 7.0 stable"))
	hits, _, _ := m.Search(ctx, t1, "A", "stable")
	if len(hits) != 1 || hits[0].Text != "Aria 2.1 stable release." {
		t.Fatalf("T1 search = %v", hits)
	}
	_ = m.Delete(ctx, t2, engine.MsgRef{Peer: "A", ID: 101})
	if hits, _, _ = m.Search(ctx, t1, "A", "stable"); len(hits) != 1 {
		t.Fatal("deleting in T2 removed T1's record")
	}
}

// server is the truth a reconcile re-reads: live messages by ID, newest first.
type server struct {
	msgs     map[int]engine.Message
	pageSize int
	history  int
}

func (s *server) ids() []int {
	var out []int
	for id := range s.msgs {
		out = append(out, id)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(out)))
	return out
}

func (s *server) History(_ context.Context, _ engine.Account, _ string, c engine.Cursor) (engine.Page, error) {
	s.history++
	below := 1 << 30
	if c != "" {
		below, _ = strconv.Atoi(string(c))
	}
	var p engine.Page
	for _, id := range s.ids() {
		if id < below && len(p.Messages) < s.pageSize {
			p.Messages = append(p.Messages, s.msgs[id])
		}
	}
	if len(p.Messages) == 0 {
		return engine.Page{End: true}, nil
	}
	p.Next = engine.Cursor(strconv.Itoa(p.Messages[len(p.Messages)-1].Ref.ID))
	return p, nil
}

func (s *server) Fetch(_ context.Context, _ engine.Account, refs []engine.MsgRef) ([]engine.Message, []engine.MsgRef, error) {
	var found []engine.Message
	var gone []engine.MsgRef
	for _, r := range refs {
		if m, ok := s.msgs[r.ID]; ok {
			found = append(found, m)
		} else {
			gone = append(gone, r)
		}
	}
	return found, gone, nil
}

func at(peer string, id int, text string, d time.Time) engine.Message {
	m := msg(peer, id, text)
	m.Date = d
	return m
}

func TestAnOpenGapMakesLocalHitsUnverifiedUntilReconciled(t *testing.T) {
	m := open(t)
	_ = m.Upsert(ctx, t1, msg("B", 203, "نرگس ۳.۰ پايدار منتشر شد."))
	if _, reason, _ := m.Search(ctx, t1, "B", "پایدار"); reason != "" {
		t.Fatalf("unverified without a gap: %q", reason)
	}
	if err := m.MarkGap(ctx, t1, "B", "update_gap"); err != nil {
		t.Fatal(err)
	}
	_ = m.MarkGap(ctx, t1, "B", "later_reason") // the first reason stays
	hits, reason, _ := m.Search(ctx, t1, "B", "پایدار")
	if len(hits) != 1 || reason != "update_gap" {
		t.Fatalf("hits=%d reason=%q", len(hits), reason)
	}
	if _, reason, _ := m.Search(ctx, t2, "B", "پایدار"); reason != "" {
		t.Fatal("a gap in one account marked another")
	}
}

func TestReconcileAppliesEditsAndDeletionsTheUpdateStreamLost(t *testing.T) {
	m := open(t)
	_ = m.Upsert(ctx, t1, at("A", 103, "Cedar 4.0 marked stable in the announcement.", day))
	_ = m.Upsert(ctx, t1, at("A", 104, "Office hours moved to Monday.", day))
	_ = m.MarkGap(ctx, t1, "A", "update_gap")

	edited := at("A", 103, "Cedar 4.0 beta, earlier label corrected", day)
	edited.Edited = day.Add(time.Hour)
	srv := &server{pageSize: 2, msgs: map[int]engine.Message{
		103: edited, // 104 was deleted on the server
		106: at("A", 106, "Birch 1.0 stable release.", day.Add(2*time.Hour)),
	}}
	rep, err := m.Reconcile(ctx, srv, t1, "A", Bounds{Since: day.Add(-time.Hour), MaxPages: 5})
	if err != nil || !rep.Complete || rep.Added != 1 || rep.Edited != 1 || rep.Deleted != 1 {
		t.Fatalf("report = %+v err=%v", rep, err)
	}
	if r, _, _ := m.Get(ctx, t1, engine.MsgRef{Peer: "A", ID: 103}); r.Version != 2 || r.Text != edited.Text {
		t.Errorf("103 = %+v", r)
	}
	if r, _, _ := m.Get(ctx, t1, engine.MsgRef{Peer: "A", ID: 104}); !r.Deleted {
		t.Errorf("104 not tombstoned")
	}
	if _, ok, _ := m.Get(ctx, t1, engine.MsgRef{Peer: "A", ID: 106}); !ok {
		t.Errorf("106 not backfilled")
	}
	if _, open, _ := m.Gap(ctx, t1, "A"); open {
		t.Errorf("gap still open after a complete reconcile")
	}
}

func TestReconcileThatHitsItsPageCapKeepsTheGapOpen(t *testing.T) {
	m := open(t)
	_ = m.MarkGap(ctx, t1, "A", "tracking_started")
	srv := &server{pageSize: 1, msgs: map[int]engine.Message{}}
	for id := 101; id <= 106; id++ {
		srv.msgs[id] = at("A", id, "post", day)
	}
	rep, err := m.Reconcile(ctx, srv, t1, "A", Bounds{Since: day.Add(-time.Hour), MaxPages: 2})
	if err != nil || rep.Complete || rep.Reason != "page_cap" {
		t.Fatalf("report = %+v err=%v", rep, err)
	}
	if reason, open, _ := m.Gap(ctx, t1, "A"); !open || reason != "tracking_started" {
		t.Fatalf("gap = %q open=%v", reason, open)
	}
}

func TestReconcileStopsPagingAtTheNewestRecordItAlreadyHolds(t *testing.T) {
	m := open(t)
	srv := &server{pageSize: 2, msgs: map[int]engine.Message{}}
	for id := 101; id <= 110; id++ {
		srv.msgs[id] = at("A", id, "post", day)
		if id <= 108 {
			_ = m.Upsert(ctx, t1, srv.msgs[id])
		}
	}
	rep, err := m.Reconcile(ctx, srv, t1, "A", Bounds{Since: day.Add(-time.Hour), MaxPages: 10})
	if err != nil || !rep.Complete || rep.Added != 2 {
		t.Fatalf("report = %+v err=%v", rep, err)
	}
	if srv.history > 2 {
		t.Fatalf("paged %d times to add two records", srv.history)
	}
}

func TestReconcileAddsEverythingMissedBelowATopMessageStoredDuringTheGap(t *testing.T) {
	m := open(t)
	srv := &server{pageSize: 3, msgs: map[int]engine.Message{}}
	for id := 100; id <= 109; id++ {
		srv.msgs[id] = at("A", id, "post", day)
		if id <= 105 {
			_ = m.Upsert(ctx, t1, srv.msgs[id])
		}
	}
	_ = m.MarkGap(ctx, t1, "A", "update_gap")
	// The too-long reply carries the newest message, which is stored. It
	// must not be mistaken for the point the mirror is complete down to.
	_ = m.Upsert(ctx, t1, srv.msgs[109])
	rep, err := m.Reconcile(ctx, srv, t1, "A", Bounds{Since: day.Add(-time.Hour), MaxPages: 10})
	if err != nil || !rep.Complete || rep.Added != 3 {
		t.Fatalf("report = %+v err=%v, want 106-108 added", rep, err)
	}
	for id := 106; id <= 108; id++ {
		if _, ok, _ := m.Get(ctx, t1, engine.MsgRef{Peer: "A", ID: id}); !ok {
			t.Errorf("A/%d still missing and the gap was closed", id)
		}
	}
}

// regap reports a new gap while the reconcile is re-reading.
type regap struct {
	*server
	m *Mirror
}

func (r regap) Fetch(ctx context.Context, a engine.Account, refs []engine.MsgRef) ([]engine.Message, []engine.MsgRef, error) {
	_ = r.m.MarkGap(ctx, a, "A", "update_gap")
	return r.server.Fetch(ctx, a, refs)
}

func TestAGapReportedWhileAReconcileRunsStaysOpen(t *testing.T) {
	m := open(t)
	srv := &server{pageSize: 3, msgs: map[int]engine.Message{101: at("A", 101, "post", day)}}
	_ = m.Upsert(ctx, t1, srv.msgs[101])
	_ = m.MarkGap(ctx, t1, "A", "update_gap")
	if _, err := m.Reconcile(ctx, regap{srv, m}, t1, "A", Bounds{Since: day.Add(-time.Hour), MaxPages: 5}); err != nil {
		t.Fatal(err)
	}
	if _, open, _ := m.Gap(ctx, t1, "A"); !open {
		t.Fatal("a gap reported during the reconcile was erased by it")
	}
}

func TestTwoEditsInTheSameSecondAreEachCountedOnceUnderReplay(t *testing.T) {
	m := open(t)
	orig := msg("A", 103, "Cedar 4.0 marked stable in the announcement.")
	e1, e2 := msg("A", 103, "Cedar 4.0 beta"), msg("A", 103, "Cedar 4.0 beta, earlier label corrected")
	e1.Edited, e2.Edited = day.Add(time.Hour), day.Add(time.Hour)
	for i := 0; i < 2; i++ {
		for _, v := range []engine.Message{orig, e1, e2} {
			if err := m.Upsert(ctx, t1, v); err != nil {
				t.Fatal(err)
			}
		}
	}
	r, _, _ := m.Get(ctx, t1, engine.MsgRef{Peer: "A", ID: 103})
	if r.Version != 3 || r.Text != e2.Text {
		t.Fatalf("version=%d text=%q, want 3 versions ending on the last edit", r.Version, r.Text)
	}
	_ = m.Upsert(ctx, t1, e1)
	if r, _, _ = m.Get(ctx, t1, engine.MsgRef{Peer: "A", ID: 103}); r.Text != e2.Text {
		t.Fatalf("a replayed earlier edit reverted the text to %q", r.Text)
	}
}

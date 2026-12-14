package state

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/gotd/td/telegram/updates"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

var ctx = context.Background()

func open(t *testing.T, path string) *Store {
	t.Helper()
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return New(db)
}

func TestSettersFailBeforeTheAccountStateExists(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.db"))
	// gotd requires this: it tells "no state yet" apart from a stored zero.
	if err := s.SetPts(ctx, 1, 5); err == nil {
		t.Fatal("SetPts succeeded without a state row")
	}
}

func TestStateAndChannelCheckpointsSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	s := open(t, path)
	if err := s.SetState(ctx, 1, updates.State{Pts: 10, Qts: 2, Date: 3, Seq: 4}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPts(ctx, 1, 11); err != nil {
		t.Fatal(err)
	}
	if err := s.SetChannelPts(ctx, 1, 42, 7); err != nil {
		t.Fatal(err)
	}
	if err := s.SetChannelAccessHash(ctx, 1, 42, 999); err != nil {
		t.Fatal(err)
	}

	r := open(t, path)
	st, found, err := r.GetState(ctx, 1)
	if err != nil || !found || st != (updates.State{Pts: 11, Qts: 2, Date: 3, Seq: 4}) {
		t.Fatalf("state = %+v found=%v err=%v", st, found, err)
	}
	if pts, found, _ := r.GetChannelPts(ctx, 1, 42); !found || pts != 7 {
		t.Fatalf("channel pts = %d found=%v", pts, found)
	}
	if h, found, _ := r.GetChannelAccessHash(ctx, 1, 42); !found || h != 999 {
		t.Fatalf("hash = %d found=%v", h, found)
	}
}

func TestCheckpointsAndHashesAreScopedToTheAuthorizedUser(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.db"))
	_ = s.SetState(ctx, 1, updates.State{Pts: 1})
	_ = s.SetChannelPts(ctx, 1, 42, 7)
	_ = s.SetChannelAccessHash(ctx, 1, 42, 999)
	_ = s.SetUserAccessHash(ctx, 1, 77, 555)

	if _, found, _ := s.GetState(ctx, 2); found {
		t.Fatal("user 2 sees user 1 state")
	}
	if _, found, _ := s.GetChannelPts(ctx, 2, 42); found {
		t.Fatal("user 2 sees user 1 channel pts")
	}
	// An access hash is only valid for the account that received it.
	if _, found, _ := s.GetChannelAccessHash(ctx, 2, 42); found {
		t.Fatal("user 2 sees user 1 channel hash")
	}
	if _, found, _ := s.GetUserAccessHash(ctx, 2, 77); found {
		t.Fatal("user 2 sees user 1 user hash")
	}
	var seen []int64
	_ = s.ForEachChannels(ctx, 2, func(_ context.Context, id int64, _ int) error { seen = append(seen, id); return nil })
	if len(seen) != 0 {
		t.Fatalf("user 2 iterates %v", seen)
	}
	_ = s.ForEachChannels(ctx, 1, func(_ context.Context, id int64, _ int) error { seen = append(seen, id); return nil })
	if len(seen) != 1 || seen[0] != 42 {
		t.Fatalf("user 1 iterates %v", seen)
	}
}

func TestAPendingJoinRequestSurvivesReopenSoItIsNotSentTwice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	s := open(t, path)
	// An invite that needs approval has no channel ID yet.
	if err := s.SavePeer(ctx, 1, Peer{Name: "C", Ref: "+c", Join: JoinRequested}); err != nil {
		t.Fatal(err)
	}
	p, found, err := open(t, path).Peer(ctx, 1, "C")
	if err != nil || !found || p.Join != JoinRequested || p.ChannelID != 0 || p.Ref != "+c" {
		t.Fatalf("peer = %+v found=%v err=%v", p, found, err)
	}
	if _, found, _ := s.Peer(ctx, 2, "C"); found {
		t.Fatal("user 2 sees user 1's source")
	}
}

func TestAPeerIsFoundByChannelIDOnceItIsKnown(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.db"))
	_ = s.SavePeer(ctx, 1, Peer{Name: "C", Ref: "+c", Join: JoinRequested})
	if err := s.SavePeer(ctx, 1, Peer{Name: "C", Ref: "+c", ChannelID: 1003, Join: JoinMember}); err != nil {
		t.Fatal(err)
	}
	name, public, found, err := s.PeerName(ctx, 1, 1003)
	if err != nil || !found || name != "C" || public {
		t.Fatalf("name=%q public=%v found=%v err=%v", name, public, found, err)
	}
	if p, _, _ := s.Peer(ctx, 1, "C"); p.Join != JoinMember {
		t.Fatal("pending flag kept after approval")
	}
}

func TestARunThatDidNotEndCleanlyIsReportedOnTheNextStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.db")
	s := open(t, path)
	if unclean, err := s.BeginRun(ctx, 1); err != nil || unclean {
		t.Fatalf("first start: unclean=%v err=%v", unclean, err)
	}
	// No EndRun: the process died.
	if unclean, _ := open(t, path).BeginRun(ctx, 1); !unclean {
		t.Fatal("a crashed run was not reported")
	}
	_ = s.EndRun(ctx, 1)
	if unclean, _ := s.BeginRun(ctx, 1); unclean {
		t.Fatal("a clean stop was reported as a crash")
	}
	if unclean, _ := s.BeginRun(ctx, 2); unclean {
		t.Fatal("user 2 inherited user 1's run state")
	}
}

func TestPeersListsOnlyTheUsersOwnSources(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.db"))
	_ = s.SavePeer(ctx, 1, Peer{Name: "B", Ref: "+b", ChannelID: 1002})
	_ = s.SavePeer(ctx, 1, Peer{Name: "A", Ref: "@a", ChannelID: 1001, Public: true})
	_ = s.SavePeer(ctx, 2, Peer{Name: "Z", Ref: "@z", ChannelID: 1001})
	ps, err := s.Peers(ctx, 1)
	if err != nil || len(ps) != 2 || ps[0].Name != "A" || ps[1].Name != "B" {
		t.Fatalf("peers = %+v err=%v", ps, err)
	}
}

func TestHashPage(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "page.db"))
	page := []PeerHash{{"user", 10, 11}, {"channel", 10, 12}}
	if err := s.SaveHashes(ctx, 3, page); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_page BEFORE INSERT ON access_hash WHEN NEW.hash=99 BEGIN SELECT RAISE(ABORT,'fail page'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveHashes(ctx, 3, []PeerHash{{"user", 10, 15}, {"channel", 10, 99}}); err == nil {
		t.Fatal("accepted rejected page")
	}
	if h, ok, err := s.GetUserAccessHash(ctx, 3, 10); err != nil || !ok || h != 11 {
		t.Fatal("partial write", h, ok, err)
	}
	page[1].Hash = 18
	if err := s.SaveHashes(ctx, 3, page); err != nil {
		t.Fatal(err)
	}
	if h, ok, err := s.GetChannelAccessHash(ctx, 3, 10); err != nil || !ok || h != 18 {
		t.Fatal(h, ok, err)
	}
}

// Two records can turn out to be one channel, once an invite is accepted. What
// is known of either stays.
func TestTwoRecordsOfOneChannelBecomeOne(t *testing.T) {
	for name, c := range map[string]struct{ first, second, want string }{
		"a member by the second":     {JoinNone, JoinMember, JoinMember},
		"a member by the first":      {JoinMember, JoinUncertain, JoinMember},
		"one waits":                  {JoinRefused, JoinRequested, JoinRequested},
		"one had no answer":          {JoinNone, JoinUncertain, JoinUncertain},
		"nothing is known of either": {JoinNone, JoinNone, JoinNone},
	} {
		t.Run(name, func(t *testing.T) {
			s := open(t, filepath.Join(t.TempDir(), "s.db"))
			save := func(p Peer) {
				t.Helper()
				if err := s.SavePeer(ctx, 1, p); err != nil {
					t.Fatal(err)
				}
			}
			save(Peer{Name: "@c", Ref: "@c", ChannelID: 1003, Public: true, Join: c.first})
			save(Peer{Name: "+c", Ref: "+c"})
			save(Peer{Name: "+d", Ref: "+d", ChannelID: 1004})
			save(Peer{Name: "+c", Ref: "+c", ChannelID: 1003, Public: true, Join: c.second})
			for _, n := range []string{"@c", "+c"} {
				p, found, err := s.Peer(ctx, 1, n)
				if err != nil || !found || p.Name != "@c" || p.Ref != "@c" || p.Join != c.want {
					t.Errorf("%s: %+v %v %v", n, p, found, err)
				}
			}
			if ps, err := s.Peers(ctx, 1); err != nil || len(ps) != 2 {
				t.Errorf("records: %+v %v", ps, err)
			}
			// Another user has names of their own.
			if _, found, _ := s.Peer(ctx, 2, "+c"); found {
				t.Error("user 2 sees user 1's alias")
			}
		})
	}
}

func TestAJoinIsClaimedOnce(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.db"))
	for _, p := range []Peer{{Name: "@c", Ref: "@c", ChannelID: 1003}, {Name: "+c", Ref: "+c", ChannelID: 1003}} {
		if err := s.SavePeer(ctx, 1, p); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []bool{true, false} {
		if got, err := s.ClaimJoin(ctx, 1, []string{"+c", "@c"}[i]); err != nil || got != want {
			t.Errorf("claim %d: %v %v", i+1, got, err)
		}
	}
	for state, free := range map[string]bool{JoinNone: true, JoinRefused: true, JoinMember: false, JoinRequested: false, JoinUncertain: false} {
		if _, err := s.SetJoin(ctx, 1, "+c", state); err != nil {
			t.Fatal(err)
		}
		if got, err := s.ClaimJoin(ctx, 1, "@c"); err != nil || got != free {
			t.Errorf("claimed when %q: %v %v", state, got, err)
		}
	}
	if found, err := s.SetJoin(ctx, 1, "@nobody", JoinNone); found || err != nil {
		t.Errorf("a source that is not there: %v %v", found, err)
	}
}

// A look that is written down late knows less than what is on record.
func TestALateRecordTakesNothingAway(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.db"))
	for _, p := range []Peer{{Name: "+c", Ref: "+c", ChannelID: 1003, Public: true, Join: JoinUncertain}, {Name: "+c", Ref: "+c"},
		{Name: "@c", Ref: "@c", ChannelID: 1003, Public: true}, {Name: "@c", Ref: "@c"}} {
		if err := s.SavePeer(ctx, 1, p); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"+c", "@c"} {
		if p, _, err := s.Peer(ctx, 1, name); err != nil || p.Name != "+c" || p.ChannelID != 1003 || !p.Public || p.Join != JoinUncertain {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
	if ps, err := s.Peers(ctx, 1); err != nil || len(ps) != 1 {
		t.Errorf("records: %+v %v", ps, err)
	}
}

func TestSeedingChannelPositionsKeepsANewerOne(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.db"))
	if err := s.SetChannelPts(ctx, 1, 42, 50); err != nil {
		t.Fatal(err)
	}
	if err := s.SeedChannelPts(ctx, 1, map[int64]int{42: 7, 43: 8}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]int{42: 50, 43: 8} {
		if pts, found, _ := s.GetChannelPts(ctx, 1, id); !found || pts != want {
			t.Errorf("channel %d pts = %d found=%v, want %d", id, pts, found, want)
		}
	}
}

func TestALateMembershipCheckCannotClearANewerJoin(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "s.db"))
	if err := s.SavePeer(ctx, 1, Peer{Name: "@c", Ref: "@c", Join: JoinMember}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ClearMember(ctx, 1, "@c"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := s.ClaimJoin(ctx, 1, "@c"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := s.ClearMember(ctx, 1, "@c"); ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := s.ClaimJoin(ctx, 1, "@c"); ok || err != nil {
		t.Errorf("a second claim: %v %v", ok, err)
	}
}

package gotd_test

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
)

var errCut = errors.New("connection reset")

// An operation of two steps says which were made. Nothing undoes the first.
func TestAnOperationOfTwoStepsSaysWhatWasDone(t *testing.T) {
	refused := script.Refusal(400, "CHAT_ADMIN_REQUIRED")
	for name, c := range map[string]struct {
		op     engine.AdminOp
		fail   int // the step, or 0
		err    error
		done   []string
		left   string
		undone bool // nothing at all was done
	}{
		"kick":                        {op: engine.AdminOp{Op: "kick", User: "user:502"}},
		"kick, the ban is refused":    {engine.AdminOp{Op: "kick", User: "user:502"}, 1, refused, nil, "", true},
		"kick, no answer to the ban":  {engine.AdminOp{Op: "kick", User: "user:502"}, 1, errCut, nil, "", false},
		"kick, the unban is refused":  {engine.AdminOp{Op: "kick", User: "user:502"}, 2, refused, []string{"banned"}, "not yet unbanned", false},
		"kick, no answer to unban":    {engine.AdminOp{Op: "kick", User: "user:502"}, 2, errCut, []string{"banned"}, "not yet unbanned", false},
		"edit":                        {op: engine.AdminOp{Op: "edit", Title: "t", About: "a"}},
		"edit, the title is refused":  {engine.AdminOp{Op: "edit", Title: "t", About: "a"}, 1, refused, nil, "", true},
		"edit, the about is refused":  {engine.AdminOp{Op: "edit", Title: "t", About: "a"}, 2, refused, []string{"title changed"}, "about not changed", false},
		"edit, no answer to about":    {engine.AdminOp{Op: "edit", Title: "t", About: "a"}, 2, errCut, []string{"title changed"}, "about not changed", false},
		"edit of the about, no title": {engine.AdminOp{Op: "edit", About: "a"}, 1, refused, nil, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			l, srv := listedLane(t)
			steps := 0
			step := func() (*tg.Updates, error) {
				if steps++; steps == c.fail {
					return nil, c.err
				}
				return &tg.Updates{}, nil
			}
			script.Answer(srv, func(*tg.ChannelsEditBannedRequest) (*tg.Updates, error) { return step() })
			script.Answer(srv, func(*tg.ChannelsEditTitleRequest) (*tg.Updates, error) { return step() })
			script.Answer(srv, func(*tg.MessagesEditChatAboutRequest) (*tg.BoolTrue, error) {
				_, err := step()
				return &tg.BoolTrue{}, err
			})
			c.op.Chat = "channel:701"
			_, err := l.Engine.Admin(ctx, t1, c.op)
			var part *engine.PartlyDone
			switch {
			case c.fail == 0:
				if err != nil {
					t.Error(err)
				}
			case len(c.done) == 0:
				if err == nil || errors.As(err, &part) || errors.Is(err, engine.ErrDenied) != c.undone {
					t.Errorf("%v", err)
				}
			case !errors.As(err, &part) || !slices.Equal(part.Done, c.done) || part.Left != c.left || part.Err == nil:
				t.Errorf("%v", err)
			case errors.Is(err, engine.ErrDenied):
				t.Error("it passes for a refusal, which would mean that nothing was done")
			}
		})
	}
}

// A shared folder has an id like any other.
func TestANewFolderTakesAFreeId(t *testing.T) {
	l, srv := listedLane(t)
	script.Answer(srv, func(*tg.MessagesGetDialogFiltersRequest) (*tg.MessagesDialogFilters, error) {
		return &tg.MessagesDialogFilters{Filters: []tg.DialogFilterClass{&tg.DialogFilterDefault{}, &tg.DialogFilter{ID: 2, Title: tg.TextWithEntities{Text: "a"}},
			&tg.DialogFilterChatlist{ID: 3, Title: tg.TextWithEntities{Text: "shared"}}}}, nil
	})
	var saved int
	script.Answer(srv, func(req *tg.MessagesUpdateDialogFilterRequest) (*tg.BoolTrue, error) {
		saved = req.ID
		return &tg.BoolTrue{}, nil
	})
	if res, err := l.Engine.Admin(ctx, t1, engine.AdminOp{Op: "folder_create", Title: "new", Chats: []string{"user:501"}}); err != nil || res.ID != 4 || saved != 4 {
		t.Errorf("%+v %v, saved as %d", res, err, saved)
	}
}

func TestAChatTakenOutOfAFolderIsNotPinnedThere(t *testing.T) {
	l, srv := listedLane(t)
	one, two := &tg.InputPeerUser{UserID: 501, AccessHash: 1}, &tg.InputPeerUser{UserID: 502, AccessHash: 1}
	script.Answer(srv, func(*tg.MessagesGetDialogFiltersRequest) (*tg.MessagesDialogFilters, error) {
		return &tg.MessagesDialogFilters{Filters: []tg.DialogFilterClass{&tg.DialogFilter{ID: 2, Title: tg.TextWithEntities{Text: "a"},
			PinnedPeers: []tg.InputPeerClass{one, two}, IncludePeers: []tg.InputPeerClass{}}}}, nil
	})
	var pinned []int64
	script.Answer(srv, func(req *tg.MessagesUpdateDialogFilterRequest) (*tg.BoolTrue, error) {
		pinned = nil
		for _, p := range req.Filter.(*tg.DialogFilter).PinnedPeers {
			pinned = append(pinned, p.(*tg.InputPeerUser).UserID)
		}
		return &tg.BoolTrue{}, nil
	})
	if _, err := l.Engine.Admin(ctx, t1, engine.AdminOp{Op: "folder_edit", FolderID: 2, Chats: []string{"user:502"}}); err != nil || !slices.Equal(pinned, []int64{502}) {
		t.Errorf("pinned %v, %v", pinned, err)
	}
	// Who only renames it keeps them.
	if _, err := l.Engine.Admin(ctx, t1, engine.AdminOp{Op: "folder_edit", FolderID: 2, Title: "b"}); err != nil || !slices.Equal(pinned, []int64{501, 502}) {
		t.Errorf("renamed: pinned %v, %v", pinned, err)
	}
}

// A group exists once Telegram says so, whatever fails afterwards.
func TestACreatedGroupIsToldThoughItCannotBeRemembered(t *testing.T) {
	l, srv := listedLane(t)
	script.Answer(srv, func(*tg.ChannelsCreateChannelRequest) (*tg.Updates, error) {
		if _, err := l.DB.Exec(`DROP TABLE access_hash`); err != nil {
			t.Error(err)
		}
		return &tg.Updates{Chats: []tg.ChatClass{&tg.Channel{ID: 999, AccessHash: 5, Title: "x", Megagroup: true, Photo: &tg.ChatPhotoEmpty{}}}}, nil
	})
	if res, err := l.Engine.Admin(ctx, t1, engine.AdminOp{Op: "group_create", Title: "x", Kind: "supergroup"}); err != nil || res.Chat != "channel:999" {
		t.Errorf("%+v %v", res, err)
	}
}

// joinLane resolves sources by their references, as the service does.
func joinLane(t *testing.T) (*script.Lane, *script.Server) {
	t.Helper()
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	l.Client(t1).Sources = nil
	return l, l.Servers[t1]
}

func resolve(t *testing.T, l *script.Lane, ref string) string {
	t.Helper()
	peer, err := l.Engine.Resolve(ctx, t1, ref)
	if err != nil {
		t.Fatalf("resolve %s: %v", ref, err)
	}
	return peer
}

// One channel can be named by its handle and by an invite link.
func TestAChannelUnderTwoNamesIsOne(t *testing.T) {
	l, srv := joinLane(t)
	byName := resolve(t, l, "@a_channel")
	if o, err := l.Engine.Join(ctx, t1, byName); err != nil || o != engine.Joined {
		t.Fatal(o, err)
	}
	script.Answer(srv, func(*tg.MessagesCheckChatInviteRequest) (*tg.ChatInviteAlready, error) {
		p, _, _ := l.Store.Peer(ctx, l.UserIDs[t1], "@a_channel")
		hash, _, _ := l.Store.GetChannelAccessHash(ctx, l.UserIDs[t1], p.ChannelID)
		return &tg.ChatInviteAlready{Chat: &tg.Channel{ID: p.ChannelID, AccessHash: hash, Title: "A", Username: "a_channel", Photo: &tg.ChatPhotoEmpty{}}}, nil
	})
	byLink := resolve(t, l, "+toA")
	if m, err := l.Engine.Membership(ctx, t1, byLink); err != nil || m != engine.Member {
		t.Errorf("by its link: %v %v", m, err)
	}
	if o, err := l.Engine.Join(ctx, t1, "+toA"); err != nil || o != engine.AlreadyMember || srv.Calls()["join:A"] != 1 {
		t.Errorf("joined by its link: %v %v, %d requests", o, err, srv.Calls()["join:A"])
	}
	for _, name := range []string{"+toA", "@a_channel"} {
		page, err := l.Engine.History(ctx, t1, name, "")
		if err != nil || len(page.Messages) == 0 || page.Messages[0].Ref.Peer != name {
			t.Errorf("read as %s: %+v %v", name, page, err)
		}
	}
	if peers, err := l.Store.Peers(ctx, l.UserIDs[t1]); err != nil || len(peers) != 1 {
		t.Errorf("records: %+v %v", peers, err)
	}
	// It stays so after a restart.
	if again := resolve(t, l, "+toA"); again != byLink {
		t.Errorf("resolved as %s, then %s", byLink, again)
	}
}

func TestJoinsAtOnceSendOneRequest(t *testing.T) {
	for name, engines := range map[string]int{"of one engine": 1, "of engines that share only the database": 12} {
		t.Run(name, func(t *testing.T) {
			for round := range 10 {
				ref := []string{"@a_channel", "+invC"}[round%2]
				l, srv := joinLane(t)
				peer := resolve(t, l, ref)
				var all []*gotd.Engine
				for range engines {
					all = append(all, gotd.New(&gotd.Client{Account: t1, UserID: l.UserIDs[t1], API: l.Client(t1).API, Store: l.Store, PageSize: 100}))
				}
				var wg sync.WaitGroup
				var mu sync.Mutex
				seen := map[engine.JoinOutcome]int{}
				start := make(chan struct{})
				for i := range 12 {
					wg.Go(func() {
						<-start
						o, err := all[i%engines].Join(ctx, t1, peer)
						if err != nil {
							t.Error(err)
						}
						mu.Lock()
						defer mu.Unlock()
						seen[o]++
					})
				}
				close(start)
				wg.Wait()
				if calls := srv.Calls(); calls["join:A"]+calls["join_request:C"] != 1 {
					t.Errorf("%s: %v", ref, calls)
				}
				// Calls of one engine wait for the one under way and tell its outcome.
				if engines == 1 && seen[engine.Unanswered] != 0 {
					t.Errorf("%s: outcomes %v", ref, seen)
				}
			}
		})
	}
}

// Who left a channel can join it again.
func TestAChannelThatWasLeftIsJoinedAgain(t *testing.T) {
	l, srv := joinLane(t)
	peer := resolve(t, l, "@a_channel")
	if o, err := l.Engine.Join(ctx, t1, peer); err != nil || o != engine.Joined {
		t.Fatal(o, err)
	}
	script.Answer(srv, func(*tg.ChannelsGetChannelsRequest) (*tg.MessagesChats, error) {
		return &tg.MessagesChats{Chats: []tg.ChatClass{&tg.Channel{ID: 1, Title: "A", Left: true, Photo: &tg.ChatPhotoEmpty{}}}}, nil
	})
	if m, err := l.Engine.Membership(ctx, t1, peer); err != nil || m != engine.NotMember {
		t.Fatal(m, err)
	}
	if o, err := l.Engine.Join(ctx, t1, peer); err != nil || o != engine.Joined || srv.Calls()["join:A"] != 2 {
		t.Errorf("%v %v, %d requests", o, err, srv.Calls()["join:A"])
	}
}

// Telegram does not say whether a request waits, so nothing repeats one whose
// answer was lost. A person can.
func TestAnUncertainJoinWaitsForAPerson(t *testing.T) {
	for ref, name := range map[string]string{"@a_channel": "join:A", "+invC": "join_request:C"} {
		l, srv := joinLane(t)
		peer := resolve(t, l, ref)
		asked := 0
		script.Answer(srv, func(*tg.ChannelsJoinChannelRequest) (*tg.MessagesChatInviteJoinResultOk, error) {
			asked++
			return nil, errCut
		})
		if ref == "+invC" {
			srv.LoseNextJoinAnswer()
		}
		if o, err := l.Engine.Join(ctx, t1, peer); err == nil {
			t.Fatalf("%s: %v without an answer", ref, o)
		}
		requests := func() int { return asked + srv.Calls()[name] }
		if m, err := l.Engine.Membership(ctx, t1, peer); err != nil || m != engine.JoinUnknown {
			t.Errorf("%s: membership %v %v", ref, m, err)
		}
		for range 2 {
			if o, err := l.Engine.Join(ctx, t1, peer); err != nil || o != engine.Unanswered || requests() != 1 {
				t.Errorf("%s: again %v %v, %d requests", ref, o, err, requests())
			}
		}
		if err := l.Engine.ForgetJoin(ctx, t1, ref); err != nil {
			t.Fatal(err)
		}
		if m, err := l.Engine.Membership(ctx, t1, peer); err != nil || m != engine.NotMember {
			t.Errorf("%s: after a reset: %v %v", ref, m, err)
		}
		p, _, _ := l.Store.Peer(ctx, l.UserIDs[t1], ref)
		if p.Join != state.JoinNone {
			t.Errorf("%s is still %q", ref, p.Join)
		}
	}
}

func TestAJoinKeepsItsStateOnRecord(t *testing.T) {
	l, _ := joinLane(t)
	for ref, want := range map[string]string{"@a_channel": state.JoinMember, "+invC": state.JoinRequested} {
		if _, err := l.Engine.Join(ctx, t1, resolve(t, l, ref)); err != nil {
			t.Fatal(err)
		}
		if p, _, _ := l.Store.Peer(ctx, l.UserIDs[t1], ref); p.Join != want {
			t.Errorf("%s: %q, want %q", ref, p.Join, want)
		}
	}
	l, srv := joinLane(t)
	peer := resolve(t, l, "+invC")
	srv.CloseInvite("C")
	if _, err := l.Engine.Join(ctx, t1, peer); err == nil {
		t.Fatal("joined through a closed invite")
	}
	if p, _, _ := l.Store.Peer(ctx, l.UserIDs[t1], "+invC"); p.Join != state.JoinRefused {
		t.Errorf("refused: %q", p.Join)
	}
	// A refusal is an answer: whoever asks again is let.
	before := srv.Calls()["join:C"]
	if _, err := l.Engine.Join(ctx, t1, peer); err == nil || srv.Calls()["join:C"] != before+1 {
		t.Errorf("asked again: %v", err)
	}
	if !strings.HasPrefix(peer, "+") {
		t.Error(peer)
	}
}

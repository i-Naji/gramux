package chats_test

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

var ctx = context.Background()

const me = int64(42)

func newStore(t testing.TB) *chats.Store {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "service.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return chats.New(db, func() time.Time { return at(0) })
}

func at(min int) time.Time { return time.Date(2026, 12, 12, 9, min, 0, 0, time.UTC) }

func loaded(t *testing.T, s *chats.Store) {
	t.Helper()
	err := s.Replace(ctx, me, []chats.Chat{
		{Kind: chats.User, PeerID: 1, Title: "Alice", Username: "alice", TopID: 10, TopDate: at(5), Unread: 2, ReadIn: 8},
		{Kind: chats.User, PeerID: 2, Title: "Bob", TopID: 20, TopDate: at(3), ReadIn: 20},
		{Kind: chats.Bot, PeerID: 7, Title: "Shop", Username: "shop_bot", TopID: 30, TopDate: at(1), ReadIn: 30},
		{Kind: chats.Group, PeerID: 100, Title: "Family", TopID: 40, TopDate: at(4), Unread: 5, ReadIn: 35, Pinned: true},
		{Kind: chats.Channel, PeerID: 200, Title: "News", Username: "news", TopID: 900, TopDate: at(2), ReadIn: 900, Folder: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, s *chats.Store, kind string, id int64) chats.Chat {
	t.Helper()
	list, _, err := s.List(ctx, me, chats.Query{Archived: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.Kind == kind && c.PeerID == id {
			return c
		}
	}
	t.Fatalf("no %s %d in %+v", kind, id, list)
	return chats.Chat{}
}

func TestALoadedListIsListedPinnedFirstThenNewest(t *testing.T) {
	s := newStore(t)
	if st, err := s.Status(ctx, me); err != nil || st.Loaded {
		t.Fatalf("before loading: %+v %v", st, err)
	}
	loaded(t, s)
	list, counts, err := s.List(ctx, me, chats.Query{})
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, c := range list {
		titles = append(titles, c.Title)
	}
	// The archived channel is left out unless asked for.
	if got := join(titles); got != "Family Alice Bob Shop" {
		t.Errorf("order: %s", got)
	}
	want := map[string]int{"user": 2, "bot": 1, "group": 1, "channel": 1, "unread": 2, "archived": 1, "all": 5}
	if counts["supergroup"] != 0 {
		t.Errorf("supergroups counted: %v", counts)
	}
	for k, v := range want {
		if counts[k] != v {
			t.Errorf("count %s = %d, want %d (%v)", k, counts[k], v, counts)
		}
	}
	people, _, _ := s.List(ctx, me, chats.Query{Kind: chats.User})
	unread, _, _ := s.List(ctx, me, chats.Query{Unread: true, Archived: true})
	if len(people) != 2 || len(unread) != 2 {
		t.Errorf("filters: %d people, %d unread", len(people), len(unread))
	}
	if st, err := s.Status(ctx, me); err != nil || !st.Loaded || st.Stale || !st.Updated.Equal(at(0)) {
		t.Errorf("after loading: %+v %v", st, err)
	}
	// Another account's list is its own.
	if other, _, _ := s.List(ctx, 43, chats.Query{Archived: true}); len(other) != 0 {
		t.Errorf("account 43 sees %d chats", len(other))
	}
}

func join(s []string) string {
	out := ""
	for i, x := range s {
		if i > 0 {
			out += " "
		}
		out += x
	}
	return out
}

func TestAMessageMovesItsChatUpAndCountsOnceWhenItIsIncoming(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	in := chats.Message{Kind: chats.User, PeerID: 2, ID: 21, Date: at(9)}
	for range 2 { // a replayed update counts once
		if err := s.Message(ctx, me, in, nil); err != nil {
			t.Fatal(err)
		}
	}
	if bob := get(t, s, chats.User, 2); bob.Unread != 1 || bob.TopID != 21 || !bob.TopDate.Equal(at(9)) {
		t.Errorf("Bob after one incoming message: %+v", bob)
	}
	// The account's own message moves the chat but is not unread.
	if err := s.Message(ctx, me, chats.Message{Kind: chats.User, PeerID: 1, ID: 11, Date: at(10), Out: true}, nil); err != nil {
		t.Fatal(err)
	}
	if alice := get(t, s, chats.User, 1); alice.Unread != 2 || alice.TopID != 11 {
		t.Errorf("Alice after an outgoing message: %+v", alice)
	}
	// A message that mentions the account counts as a mention too.
	if err := s.Message(ctx, me, chats.Message{Kind: chats.Group, PeerID: 100, ID: 41, Date: at(11), Mention: true}, nil); err != nil {
		t.Fatal(err)
	}
	if fam := get(t, s, chats.Group, 100); fam.Unread != 6 || fam.Mentions != 1 {
		t.Errorf("Family after a mention: %+v", fam)
	}
	list, _, _ := s.List(ctx, me, chats.Query{})
	if list[0].Title != "Family" || list[1].Title != "Alice" || list[2].Title != "Bob" {
		t.Errorf("order after the messages: %s %s %s", list[0].Title, list[1].Title, list[2].Title)
	}
}

func TestAChatFirstSeenInAnUpdateIsAdded(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	carol := &chats.Chat{Kind: chats.User, PeerID: 3, Title: "Carol", Username: "carol"}
	if err := s.Message(ctx, me, chats.Message{Kind: chats.User, PeerID: 3, ID: 1, Date: at(12)}, carol); err != nil {
		t.Fatal(err)
	}
	if c := get(t, s, chats.User, 3); c.Title != "Carol" || c.Unread != 1 || c.TopID != 1 {
		t.Errorf("Carol: %+v", c)
	}
	// Without what the update said about the chat, it is added to be
	// repaired from Telegram, which knows its name.
	if err := s.Message(ctx, me, chats.Message{Kind: chats.User, PeerID: 4, ID: 1, Date: at(12)}, nil); err != nil {
		t.Fatal(err)
	}
	if due, err := s.Repairs(ctx, me); err != nil || len(due) != 1 || due[0].Chat != "user:4" {
		t.Errorf("repairs after a message of an unknown chat: %+v %v", due, err)
	}
	if st, _ := s.Status(ctx, me); st.Stale {
		t.Error("one unknown chat made the whole list stale")
	}
}

func TestReadingSetsTheUnreadCountTelegramReports(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	if err := s.ReadInbox(ctx, me, chats.Group, 100, 39, 1); err != nil {
		t.Fatal(err)
	}
	if fam := get(t, s, chats.Group, 100); fam.Unread != 1 || fam.ReadIn != 39 {
		t.Errorf("after a read: %+v", fam)
	}
	// An older read position arriving late changes nothing.
	if err := s.ReadInbox(ctx, me, chats.Group, 100, 36, 4); err != nil {
		t.Fatal(err)
	}
	if fam := get(t, s, chats.Group, 100); fam.Unread != 1 || fam.ReadIn != 39 {
		t.Errorf("after a late read: %+v", fam)
	}
	// Reading all also clears the mentions.
	if err := s.Message(ctx, me, chats.Message{Kind: chats.Group, PeerID: 100, ID: 41, Date: at(11), Mention: true}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadInbox(ctx, me, chats.Group, 100, 41, 0); err != nil {
		t.Fatal(err)
	}
	if fam := get(t, s, chats.Group, 100); fam.Unread != 0 || fam.Mentions != 0 {
		t.Errorf("after reading everything: %+v", fam)
	}
}

func TestPinsArchiveAndNamesFollowTheUpdates(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	if err := s.Pin(ctx, me, chats.User, 2, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Fold(ctx, me, chats.Channel, 200, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Rename(ctx, me, chats.Group, 100, "Family 2027", ""); err != nil {
		t.Fatal(err)
	}
	// A rename of a chat that is not in the list adds nothing.
	if err := s.Rename(ctx, me, chats.User, 99, "Stranger", ""); err != nil {
		t.Fatal(err)
	}
	if bob := get(t, s, chats.User, 2); !bob.Pinned {
		t.Errorf("Bob is not pinned: %+v", bob)
	}
	if news := get(t, s, chats.Channel, 200); news.Folder != 0 {
		t.Errorf("News is still archived: %+v", news)
	}
	if fam := get(t, s, chats.Group, 100); fam.Title != "Family 2027" {
		t.Errorf("Family is called %q", fam.Title)
	}
	if _, counts, _ := s.List(ctx, me, chats.Query{Archived: true}); counts["all"] != 5 {
		t.Errorf("a rename added a chat: %v", counts)
	}
}

func TestAStaleListIsReplacedWhole(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	if err := s.MarkStale(ctx, me); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Status(ctx, me); !st.Stale || !st.Loaded {
		t.Fatalf("after marking: %+v", st)
	}
	if err := s.Replace(ctx, me, []chats.Chat{{Kind: chats.User, PeerID: 1, Title: "Alice", TopID: 50, TopDate: at(20)}}); err != nil {
		t.Fatal(err)
	}
	list, counts, _ := s.List(ctx, me, chats.Query{Archived: true})
	if len(list) != 1 || counts["all"] != 1 || list[0].TopID != 50 {
		t.Errorf("after reloading: %+v %v", list, counts)
	}
	if st, _ := s.Status(ctx, me); st.Stale {
		t.Error("still stale after reloading")
	}
}

func TestAListIsCutAtItsLimit(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	list, counts, err := s.List(ctx, me, chats.Query{Limit: 2, Archived: true})
	if err != nil || len(list) != 2 || counts["all"] != 5 {
		t.Errorf("limit 2: %d chats, counts %v, %v", len(list), counts, err)
	}
}

// A reload pages through Telegram for a while. A message that arrived in
// between is newer than the page that listed its chat, and it stays.
func TestAReloadDoesNotUndoAMessageThatArrivedDuringIt(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	_, err := s.BeginLoad(ctx, me)
	asked := revs(t, s)
	if err := errors.Join(err, s.Message(ctx, me, chats.Message{Kind: chats.User, PeerID: 2, ID: 22, Date: at(30)}, nil),
		// The reload's page for Bob was read before that message.
		s.SavePage(ctx, me, []chats.Chat{
			{Kind: chats.User, PeerID: 1, Title: "Alice", TopID: 10, TopDate: at(5), Unread: 2, ReadIn: 8},
			{Kind: chats.User, PeerID: 2, Title: "Bob B.", TopID: 20, TopDate: at(3), ReadIn: 20},
		}, chats.Cursor{Folder: 2}, asked), s.EndLoad(ctx, me)); err != nil {
		t.Fatal(err)
	}
	bob := get(t, s, chats.User, 2)
	if bob.TopID != 22 || bob.Unread != 1 || !repairs(t, s)[2] {
		t.Errorf("Bob after the reload: %+v", bob)
	}
	if _, counts, _ := s.List(ctx, me, chats.Query{Archived: true}); counts["all"] != 2 {
		t.Errorf("chats the reload no longer lists are still there: %v", counts)
	}
}

// A basic group and a channel may carry the same number. They are two chats.
func TestABasicGroupAndAChannelWithOneNumberAreTwoChats(t *testing.T) {
	s := newStore(t)
	if err := s.Replace(ctx, me, []chats.Chat{
		{Kind: chats.Group, PeerID: 500, Title: "Small group", TopID: 1, TopDate: at(1)},
		{Kind: chats.Supergroup, PeerID: 500, Title: "Big group", TopID: 1, TopDate: at(2)},
		{Kind: chats.Bot, PeerID: 600, Title: "A bot", TopID: 1, TopDate: at(3)},
	}); err != nil {
		t.Fatal(err)
	}
	// An update names the peer by its space: a message from user 600 is
	// the bot's, though the update does not say it is a bot.
	if err := s.Message(ctx, me, chats.Message{Kind: chats.User, PeerID: 600, ID: 2, Date: at(4)}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Message(ctx, me, chats.Message{Kind: chats.Supergroup, PeerID: 500, ID: 2, Date: at(5)}, nil); err != nil {
		t.Fatal(err)
	}
	if b := get(t, s, chats.Bot, 600); b.Unread != 1 {
		t.Errorf("the bot: %+v", b)
	}
	if g := get(t, s, chats.Group, 500); g.Unread != 0 || g.TopID != 1 {
		t.Errorf("the small group took the big group's message: %+v", g)
	}
	if g := get(t, s, chats.Supergroup, 500); g.Unread != 1 {
		t.Errorf("the big group: %+v", g)
	}
}

func repairs(t *testing.T, s *chats.Store) map[int64]bool {
	t.Helper()
	due, err := s.Repairs(ctx, me)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64]bool{}
	for _, r := range due {
		_, n, _ := strings.Cut(r.Chat, ":")
		id, _ := strconv.ParseInt(n, 10, 64)
		out[id] = true
	}
	return out
}

// Telegram says which messages were deleted, not in which chat: the store
// remembers where the messages it saw belong.
func TestADeletionIsTracedToItsChatAndThatChatIsRepaired(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	for _, m := range []chats.Message{
		{Kind: chats.User, PeerID: 2, ID: 21, Date: at(9)},
		{Kind: chats.User, PeerID: 2, ID: 23, Date: at(9)},
		{Kind: chats.Group, PeerID: 100, ID: 42, Date: at(10)},
	} {
		if err := s.Message(ctx, me, m, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Deleted(ctx, me, []int{21, 999}); err != nil {
		t.Fatal(err)
	}
	// 21 is no longer Bob's newest message: only the index places it.
	if got := repairs(t, s); !got[2] || got[100] || len(got) != 1 {
		t.Errorf("chats to repair after deleting 21: %v", got)
	}
	// The newest message of a loaded chat is known too.
	if err := s.Deleted(ctx, me, []int{10}); err != nil {
		t.Fatal(err)
	}
	if got := repairs(t, s); !got[1] {
		t.Errorf("deleting Alice's newest message did not mark her chat: %v", got)
	}
	// A channel deletion names its channel.
	if err := s.DeletedInChannel(ctx, me, 200, []int{900}); err != nil {
		t.Fatal(err)
	}
	if got := repairs(t, s); !got[200] {
		t.Errorf("a channel deletion did not mark the channel: %v", got)
	}
}

func TestARepairTakesWhatTelegramSaysAboutTheChat(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	if err := s.Repair(ctx, me, chats.Group, 100); err != nil {
		t.Fatal(err)
	}
	if err := s.Repair(ctx, me, chats.User, 2); err != nil {
		t.Fatal(err)
	}
	due, err := s.Repairs(ctx, me)
	if err != nil {
		t.Fatal(err)
	}
	// Telegram answers for the group; Bob's chat is gone (deleted).
	if err := s.Repaired(ctx, me, []chats.Chat{
		{Kind: chats.Group, PeerID: 100, Title: "Family", TopID: 39, TopDate: at(4), Unread: 1, ReadIn: 38},
	}, due); err != nil {
		t.Fatal(err)
	}
	if fam := get(t, s, chats.Group, 100); fam.Unread != 1 || fam.TopID != 39 || fam.ReadIn != 38 {
		t.Errorf("Family after its repair: %+v", fam)
	}
	if len(repairs(t, s)) != 0 {
		t.Errorf("still to repair: %v", repairs(t, s))
	}
	if _, counts, _ := s.List(ctx, me, chats.Query{Archived: true}); counts["user"] != 1 {
		t.Errorf("a chat Telegram no longer has is still listed: %v", counts)
	}
}

func TestMarksAndMutesAreKept(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	if err := s.Mark(ctx, me, chats.User, 2, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Mute(ctx, me, chats.Group, 100, at(59)); err != nil {
		t.Fatal(err)
	}
	if bob := get(t, s, chats.User, 2); !bob.Marked {
		t.Errorf("Bob is not marked unread: %+v", bob)
	}
	if fam := get(t, s, chats.Group, 100); !fam.MutedUntil.Equal(at(59)) {
		t.Errorf("Family's mute: %+v", fam)
	}
	// A chat marked unread counts as unread, and reading it clears the mark.
	if _, counts, _ := s.List(ctx, me, chats.Query{}); counts["unread"] != 3 {
		t.Errorf("unread with Bob marked: %v", counts)
	}
	if err := s.ReadInbox(ctx, me, chats.User, 2, 20, 0); err != nil {
		t.Fatal(err)
	}
	if bob := get(t, s, chats.User, 2); bob.Marked {
		t.Errorf("reading did not clear the mark: %+v", bob)
	}
}

// When mentions are read, or history is cleared, the counts are no longer
// known locally.
func TestReadMentionsAndClearedHistoryCallForARepair(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	if err := s.Message(ctx, me, chats.Message{Kind: chats.Group, PeerID: 100, ID: 41, Date: at(11), Mention: true}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.ContentsRead(ctx, me, []int{41}); err != nil {
		t.Fatal(err)
	}
	if got := repairs(t, s); !got[100] {
		t.Errorf("a read mention did not mark the group: %v", got)
	}
	if err := s.Repair(ctx, me, chats.Channel, 200); err != nil {
		t.Fatal(err)
	}
	if got := repairs(t, s); !got[200] {
		t.Errorf("not marked: %v", got)
	}
}

// A load is saved page by page. If it stops, the next one goes on from where
// it stopped; when it ends, chats it did not see are dropped.
func TestALoadGoesOnFromWhereItStopped(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	cur, err := s.BeginLoad(ctx, me)
	if err != nil || cur != (chats.Cursor{}) {
		t.Fatalf("a new load: %+v %v", cur, err)
	}
	next := chats.Cursor{Folder: 0, Date: 300, ID: 7, Kind: chats.User, PeerID: 1}
	if err := s.SavePage(ctx, me, []chats.Chat{
		{Kind: chats.User, PeerID: 1, Title: "Alice", TopID: 10, TopDate: at(5), Unread: 1},
		{Kind: chats.User, PeerID: 9, Title: "Zoe", TopID: 3, TopDate: at(5)},
	}, next, revs(t, s)); err != nil {
		t.Fatal(err)
	}
	// The process stops here. A later load resumes at the saved position.
	cur, err = s.BeginLoad(ctx, me)
	if err != nil || cur != next {
		t.Fatalf("resumed at %+v, want %+v (%v)", cur, next, err)
	}
	// Until the load ends, the list keeps what it had.
	if _, counts, _ := s.List(ctx, me, chats.Query{Archived: true}); counts["all"] != 6 {
		t.Errorf("during the load: %v", counts)
	}
	if st, _ := s.Status(ctx, me); !st.Loading {
		t.Error("a load in progress is not reported")
	}
	if err := s.SavePage(ctx, me, []chats.Chat{{Kind: chats.Group, PeerID: 100, Title: "Family", TopID: 40, TopDate: at(4)}},
		chats.Cursor{Folder: 2}, revs(t, s)); err != nil {
		t.Fatal(err)
	}
	if err := s.EndLoad(ctx, me); err != nil {
		t.Fatal(err)
	}
	list, counts, _ := s.List(ctx, me, chats.Query{Archived: true})
	if counts["all"] != 3 || len(list) != 3 {
		t.Errorf("after the load: %v %+v", counts, list)
	}
	if st, _ := s.Status(ctx, me); st.Loading || st.Stale || !st.Loaded {
		t.Errorf("after the load: %+v", st)
	}
	if cur, _ := s.BeginLoad(ctx, me); cur != (chats.Cursor{}) {
		t.Errorf("the next load starts at %+v, want the beginning", cur)
	}
}

func TestOneChatIsLookedUpByItsIDSpace(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	c, ok, err := s.Get(ctx, me, chats.Group, 100)
	if err != nil || !ok || c.Title != "Family" || c.TopID != 40 || c.ReadIn != 35 || c.Unread != 5 {
		t.Fatalf("Family: %+v %v %v", c, ok, err)
	}
	// A bot is in the users' ID space.
	if c, ok, err := s.Get(ctx, me, chats.User, 7); err != nil || !ok || c.Kind != chats.Bot {
		t.Errorf("the bot by its user id: %+v %v %v", c, ok, err)
	}
	if _, ok, err := s.Get(ctx, me, chats.Channel, 100); err != nil || ok {
		t.Errorf("a channel with the group's number: %v %v", ok, err)
	}
	if _, ok, err := s.Get(ctx, me+1, chats.Group, 100); err != nil || ok {
		t.Errorf("another account's chat: %v %v", ok, err)
	}
}

// Chats muted at a time can be left out before the limit is applied.
func TestAListCanLeaveOutMutedChats(t *testing.T) {
	s := newStore(t)
	if err := s.Replace(ctx, me, []chats.Chat{
		{Kind: chats.User, PeerID: 1, TopDate: at(3), MutedUntil: at(10)},
		{Kind: chats.User, PeerID: 2, TopDate: at(2), MutedUntil: at(4)},
		{Kind: chats.User, PeerID: 3, TopDate: at(1)},
	}); err != nil {
		t.Fatal(err)
	}
	list, counts, err := s.List(ctx, me, chats.Query{NotMutedAt: at(5), Limit: 2})
	if err != nil || len(list) != 2 || list[0].PeerID != 2 || list[1].PeerID != 3 {
		t.Errorf("not muted at 5: %+v %v", list, err)
	}
	if counts["all"] != 3 {
		t.Errorf("the counts are of every chat: %v", counts)
	}
}

func revs(t *testing.T, s *chats.Store) map[string]int64 {
	t.Helper()
	m, err := s.Revs(ctx, me)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// An answer of Telegram's counts only for a chat that is as it was when it was
// asked for: a message can have come since, or the newest have been deleted,
// which lowers its number rightly.
func TestAnAnswerDoesNotOverwriteWhatHappenedSince(t *testing.T) {
	newer := func(s *chats.Store) error {
		return s.Message(ctx, me, chats.Message{Kind: chats.User, PeerID: 1, ID: 11, Date: at(9)}, nil)
	}
	deleted := func(s *chats.Store) error { return s.Deleted(ctx, me, []int{10}) }
	answers := map[string]func(t *testing.T, s *chats.Store, between func(*chats.Store) error, said []chats.Chat){
		"a repair": func(t *testing.T, s *chats.Store, between func(*chats.Store) error, said []chats.Chat) {
			if err := s.Repair(ctx, me, chats.User, 1); err != nil {
				t.Fatal(err)
			}
			asked, _ := s.Repairs(ctx, me)
			if err := errors.Join(between(s), s.Repaired(ctx, me, said, asked)); err != nil {
				t.Fatal(err)
			}
		},
		"a page of a load": func(t *testing.T, s *chats.Store, between func(*chats.Store) error, said []chats.Chat) {
			_, err := s.BeginLoad(ctx, me)
			asked := revs(t, s)
			if err := errors.Join(err, between(s), s.SavePage(ctx, me, said, chats.Cursor{Folder: 2}, asked)); err != nil {
				t.Fatal(err)
			}
		},
	}
	old := []chats.Chat{{Kind: chats.User, PeerID: 1, Title: "Alice", TopID: 10, TopDate: at(5), Unread: 2, ReadIn: 8}}
	for name, answer := range answers {
		for what, c := range map[string]struct {
			between func(*chats.Store) error
			said    []chats.Chat
			top     int
			again   bool
		}{
			"a message came":           {newer, old, 11, true},
			"the newest was deleted":   {deleted, old, 10, true},
			"nothing happened":         {func(*chats.Store) error { return nil }, []chats.Chat{{Kind: chats.User, PeerID: 1, Title: "Alice", TopID: 9, TopDate: at(4), ReadIn: 8}}, 9, false},
			"it came and is not there": {newer, nil, 11, name == "a repair"},
		} {
			s := newStore(t)
			loaded(t, s)
			answer(t, s, c.between, c.said)
			if a := get(t, s, chats.User, 1); a.TopID != c.top || repairs(t, s)[1] != c.again && len(c.said) > 0 {
				t.Errorf("%s, %s: top %d, to repair %v", name, what, a.TopID, repairs(t, s))
			}
		}
	}
}

func TestWhatHappensDuringALoadIsKept(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	_, err := s.BeginLoad(ctx, me)
	carol := &chats.Chat{Kind: chats.User, PeerID: 3, Title: "Carol"}
	if err := errors.Join(err, s.Message(ctx, me, chats.Message{Kind: chats.User, PeerID: 3, ID: 50, Date: at(12)}, carol),
		s.MarkStale(ctx, me), s.SavePage(ctx, me, nil, chats.Cursor{Folder: 2}, revs(t, s)), s.EndLoad(ctx, me)); err != nil {
		t.Fatal(err)
	}
	if c := get(t, s, chats.User, 3); c.Title != "Carol" || !repairs(t, s)[3] {
		t.Errorf("a chat that began during the load: %+v", c)
	}
	if st, _ := s.Status(ctx, me); !st.Stale || !st.Loaded {
		t.Errorf("updates were missed during the load: %+v", st)
	}
}

func TestReadingDoesNotHideANewerMessage(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	if err := errors.Join(s.Message(ctx, me, chats.Message{Kind: chats.User, PeerID: 1, ID: 11, Date: at(9)}, nil),
		s.ReadTo(ctx, me, chats.User, 1, 10)); err != nil {
		t.Fatal(err)
	}
	if a := get(t, s, chats.User, 1); a.Unread == 0 || !repairs(t, s)[1] {
		t.Errorf("after reading up to 10: %+v, to repair %v", a, repairs(t, s))
	}
}

// commits counts the commits other connections made to db so far.
func commits(t *testing.T, db *sqlite.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestACatchUpOfAHundredMessagesIsOneCommit(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "service.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := chats.New(db, func() time.Time { return at(0) })
	loaded(t, s)
	before := commits(t, db)
	err = s.Batch(ctx, func(b *chats.Store) error {
		for i := 1; i <= 100; i++ {
			if err := b.Message(ctx, me, chats.Message{Kind: chats.User, PeerID: 1, ID: 10 + i, Date: at(10)}, nil); err != nil {
				return err
			}
		}
		return b.Deleted(ctx, me, []int{11, 12})
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := commits(t, db) - before; got > 3 {
		t.Errorf("%d commits for one batch", got)
	}
	if c := get(t, s, chats.User, 1); c.TopID != 110 || c.Unread != 102 {
		t.Errorf("batch not applied: %+v", c)
	}
}

func TestABatchThatFailsChangesNothing(t *testing.T) {
	s := newStore(t)
	loaded(t, s)
	boom := errors.New("boom")
	err := s.Batch(ctx, func(b *chats.Store) error {
		if err := b.Message(ctx, me, chats.Message{Kind: chats.User, PeerID: 1, ID: 99, Date: at(10)}, nil); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if c := get(t, s, chats.User, 1); c.TopID != 10 {
		t.Errorf("a failed batch left %+v", c)
	}
}

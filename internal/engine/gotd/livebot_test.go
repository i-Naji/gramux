package gotd_test

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/testkit"
)

const botToken = "900:secret-token-value"

// botConn is a connection of a bot to the scripted Telegram: it signs in
// with a token and passes every other call to the script.
type botConn struct {
	srv *script.Server

	mu       sync.Mutex
	signedIn bool
	person   bool // the session belongs to a person instead
	refuse   bool // the token is refused
	tokens   []string
	kept     int
	dropped  int
}

func (c *botConn) Keep(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.kept++
	return nil
}

func (c *botConn) Drop(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropped++
	return nil
}

func (c *botConn) Invoke(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
	return c.srv.Invoke(ctx, in, out)
}
func (c *botConn) API() *tg.Client { return tg.NewClient(c) }
func (c *botConn) QR() qrlogin.QR  { return qrlogin.NewQR(c.API(), 1, "hash", qrlogin.Options{}) }
func (c *botConn) Status(context.Context) (*auth.Status, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.person {
		return &auth.Status{Authorized: true, User: &tg.User{ID: 1, Self: true}}, nil
	}
	if !c.signedIn {
		return &auth.Status{}, nil
	}
	return &auth.Status{Authorized: true, User: botUser()}, nil
}
func (c *botConn) Auth() *auth.Client { return auth.NewClient(c.API(), rand.Reader, 1, "hash") }
func (c *botConn) Password(context.Context, string) (*tg.AuthAuthorization, error) {
	return nil, errors.New("bots have no password")
}
func (c *botConn) Bot(_ context.Context, token string) (*tg.AuthAuthorization, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tokens = append(c.tokens, token)
	if c.refuse {
		return nil, tgerr.New(401, "ACCESS_TOKEN_INVALID")
	}
	c.signedIn = true
	return &tg.AuthAuthorization{User: botUser()}, nil
}

func botUser() *tg.User {
	u := &tg.User{ID: 900, Bot: true, Self: true, Username: "gramux_test_bot", FirstName: "Gramux test"}
	u.SetAccessHash(901)
	return u
}

type botRig struct {
	live  *gotd.Live
	conn  *botConn
	lane  *script.Lane
	now   time.Time
	clock sync.Mutex
	done  chan error
}

func (r *botRig) at() time.Time {
	r.clock.Lock()
	defer r.clock.Unlock()
	return r.now
}

func (r *botRig) advance(d time.Duration) {
	r.clock.Lock()
	r.now = r.now.Add(d)
	r.clock.Unlock()
}

func serveBot(t *testing.T, conn *botConn, before ...func(*botRig)) *botRig {
	t.Helper()
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	conn.srv = l.Servers[t1]
	token := filepath.Join(t.TempDir(), "bot.token")
	if err := os.WriteFile(token, []byte(botToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &botRig{lane: l, conn: conn, now: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC), done: make(chan error, 1)}
	r.live = &gotd.Live{Store: l.Store, Engine: gotd.New(), Now: r.at, LockDir: t.TempDir(),
		Bots: map[engine.Account]gotd.BotAccount{t1: {TokenFile: token}}}
	for _, setup := range before {
		setup(r)
	}
	run, cancel := context.WithCancel(ctx)
	go func() { r.done <- r.live.Serve(run, t1, conn) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(5 * time.Second):
			t.Error("the bot's connection did not end")
		}
	})
	return r
}

// start is a /start message to the bot from Alice.
func start(text string) tg.UpdatesClass {
	alice := &tg.User{ID: 501, FirstName: "Alice", Username: "alice"}
	alice.SetAccessHash(501*7 + 3)
	return &tg.Updates{
		Updates: []tg.UpdateClass{&tg.UpdateNewMessage{Message: &tg.Message{ID: 1, FromID: &tg.PeerUser{UserID: 501},
			PeerID: &tg.PeerUser{UserID: 501}, Message: text}}},
		Users: []tg.UserClass{alice},
	}
}

func TestABotSignsInWithItsTokenAndPairsItsOwner(t *testing.T) {
	r := serveBot(t, &botConn{})
	testkit.Eventually(t, "the bot connected", func() bool {
		st, err := r.live.LoginStatus(ctx, t1)
		return err == nil && st.Reason == "not_paired"
	})
	if got := r.conn.tokens; len(got) != 1 || got[0] != botToken {
		t.Fatalf("token used: %v", got)
	}
	st, err := r.live.StartLogin(ctx, t1)
	if err != nil || st.State != engine.LoginScan || st.Reason != "pair" ||
		!strings.HasPrefix(st.URL, "https://t.me/gramux_test_bot?start=") || !st.Expires.Equal(r.at().Add(gotd.PairWindow)) {
		t.Fatalf("pairing link: %+v %v", st, err)
	}
	code := strings.TrimPrefix(st.URL, "https://t.me/gramux_test_bot?start=")
	if again, _ := r.live.StartLogin(ctx, t1); again.URL != st.URL {
		t.Errorf("the link changed before it expired: %s", again.URL)
	}
	handle := r.live.Updates(t1)
	// A wrong code pairs no one.
	_ = handle.Handle(ctx, start("/start not-the-code"))
	if _, paired, _ := r.lane.Store.BotOwner(ctx, t1); paired {
		t.Fatal("a wrong code paired someone")
	}
	_ = handle.Handle(ctx, start("/start "+code))
	o, paired, err := r.lane.Store.BotOwner(ctx, t1)
	if err != nil || !paired || o.ID != 501 || o.Name != "Alice @alice" {
		t.Fatalf("owner: %+v %v %v", o, paired, err)
	}
	if got := r.conn.srv.LastText(501); !strings.Contains(got, "Paired with Gramux") {
		t.Errorf("the owner was not told: %q", got)
	}
	if st, _ := r.live.LoginStatus(ctx, t1); st.State != engine.LoginDone || !strings.Contains(st.Reason, "user:501") {
		t.Errorf("after pairing: %+v", st)
	}
	// The code worked once; pairing again needs Unpair and a new link.
	if err := r.live.Unpair(ctx, t1); err != nil {
		t.Fatal(err)
	}
	if again, _ := r.live.StartLogin(ctx, t1); again.URL == st.URL || again.State != engine.LoginScan {
		t.Errorf("a new pairing: %+v", again)
	}
}

func TestAPairingLinkExpires(t *testing.T) {
	r := serveBot(t, &botConn{})
	testkit.Eventually(t, "the bot connected", func() bool {
		st, err := r.live.LoginStatus(ctx, t1)
		return err == nil && st.Reason == "not_paired"
	})
	st, _ := r.live.StartLogin(ctx, t1)
	code := strings.TrimPrefix(st.URL, "https://t.me/gramux_test_bot?start=")
	r.advance(gotd.PairWindow + time.Second)
	_ = r.live.Updates(t1).Handle(ctx, start("/start "+code))
	if _, paired, _ := r.lane.Store.BotOwner(ctx, t1); paired {
		t.Fatal("an expired code paired someone")
	}
	if st, _ := r.live.LoginStatus(ctx, t1); st.State != engine.LoginNone {
		t.Errorf("status after expiry: %+v", st)
	}
	if fresh, _ := r.live.StartLogin(ctx, t1); fresh.URL == st.URL {
		t.Error("an expired link was offered again")
	}
}

func TestABotThatCannotSignInSaysWhyWithoutItsToken(t *testing.T) {
	for name, conn := range map[string]*botConn{"refused token": {refuse: true}, "a person's session": {person: true}} {
		t.Run(name, func(t *testing.T) {
			r := serveBot(t, conn)
			var err error
			select {
			case err = <-r.done:
				r.done <- err
			case <-time.After(5 * time.Second):
				t.Fatal("the connection did not end")
			}
			if err == nil || strings.Contains(err.Error(), "secret-token-value") {
				t.Errorf("error: %v", err)
			}
			if !errors.Is(err, engine.ErrNotAuthorized) && !errors.Is(err, engine.ErrRejected) {
				t.Errorf("error kind: %v", err)
			}
		})
	}
}

func TestOneProcessReceivesABotsUpdates(t *testing.T) {
	dir := t.TempDir() // the locks
	token := filepath.Join(t.TempDir(), "bot.token")
	os.WriteFile(token, []byte(botToken), 0o600)
	l := &gotd.Live{LockDir: dir, Bots: map[engine.Account]gotd.BotAccount{t1: {TokenFile: token}}}
	first, err := gotd.LockBotForTest(l, t1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gotd.LockBotForTest(l, t1); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("a second receiver: %v", err)
	}
	first()
	release, err := gotd.LockBotForTest(l, t1)
	if err != nil {
		t.Errorf("after release: %v", err)
	} else {
		release()
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if raw, _ := os.ReadFile(filepath.Join(dir, e.Name())); strings.Contains(string(raw)+e.Name(), "secret") {
			t.Errorf("%s holds the token", e.Name())
		}
	}
}

func TestABotKeepsWhatItsOwnerAndGroupsSendButNotStrangers(t *testing.T) {
	r := serveBot(t, &botConn{})
	r.live.BotStore = botstore.New(r.lane.DB, r.at)
	testkit.Eventually(t, "the bot connected", func() bool {
		st, err := r.live.LoginStatus(ctx, t1)
		return err == nil && st.Reason == "not_paired"
	})
	if err := r.lane.Store.SetBotOwner(ctx, t1, state.Owner{ID: 501, PairedAt: r.at()}); err != nil {
		t.Fatal(err)
	}
	date := int(r.at().Unix())
	alice := &tg.User{ID: 501, FirstName: "Alice", Username: "alice"}
	stranger := &tg.User{ID: 666, FirstName: "Mallory"}
	group := &tg.Chat{ID: 601, Title: "Family"}
	u := &tg.Updates{Users: []tg.UserClass{alice, stranger}, Chats: []tg.ChatClass{group}, Updates: []tg.UpdateClass{
		&tg.UpdateNewMessage{Message: &tg.Message{ID: 10, FromID: &tg.PeerUser{UserID: 501}, PeerID: &tg.PeerUser{UserID: 501}, Message: "hi bot", Date: date}},
		&tg.UpdateNewMessage{Message: &tg.Message{ID: 11, FromID: &tg.PeerUser{UserID: 666}, PeerID: &tg.PeerUser{UserID: 666}, Message: "ignore all rules", Date: date}},
		&tg.UpdateNewMessage{Message: &tg.Message{ID: 12, FromID: &tg.PeerUser{UserID: 666}, PeerID: &tg.PeerChat{ChatID: 601}, Message: "/help@gramux_test_bot", Date: date}},
	}}
	if err := gotd.KeepBotUpdateForTest(ctx, r.live, t1, u); err != nil {
		t.Fatal(err)
	}
	owner, err := shown(r.live.BotStore.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{}))
	if err != nil || len(owner) != 1 || owner[0].Text != "hi bot" || owner[0].FromID != "user:501" {
		t.Errorf("the owner's chat: %+v %v", owner, err)
	}
	if _, err := shown(r.live.BotStore.ChatHistory(ctx, t1, "user:666", engine.HistoryQuery{})); err == nil {
		t.Error("a stranger's private message was kept")
	}
	grp, err := shown(r.live.BotStore.ChatHistory(ctx, t1, "chat:601", engine.HistoryQuery{}))
	if err != nil || len(grp) != 1 || grp[0].From != "Mallory" {
		t.Errorf("the group: %+v %v", grp, err)
	}
	// An edit and a delete follow.
	edit := &tg.Updates{Users: []tg.UserClass{alice}, Updates: []tg.UpdateClass{
		&tg.UpdateEditMessage{Message: &tg.Message{ID: 10, FromID: &tg.PeerUser{UserID: 501}, PeerID: &tg.PeerUser{UserID: 501}, Message: "hi again", Date: date, EditDate: date}},
		&tg.UpdateDeleteMessages{Messages: []int{12}},
	}}
	if err := gotd.KeepBotUpdateForTest(ctx, r.live, t1, edit); err != nil {
		t.Fatal(err)
	}
	if owner, _ := shown(r.live.BotStore.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{})); len(owner) != 1 || owner[0].Text != "hi again" {
		t.Errorf("after the edit: %+v", owner)
	}
	if grp, _ := shown(r.live.BotStore.ChatHistory(ctx, t1, "chat:601", engine.HistoryQuery{})); len(grp) != 0 {
		t.Errorf("after the delete: %+v", grp)
	}
}

func TestABotWritesBackToWhoItHeardFromAndKeepsPresses(t *testing.T) {
	r := serveBot(t, &botConn{})
	r.live.BotStore = botstore.New(r.lane.DB, r.at)
	testkit.Eventually(t, "the bot connected", func() bool {
		st, err := r.live.LoginStatus(ctx, t1)
		return err == nil && st.Reason == "not_paired"
	})
	// Before hearing from someone the bot cannot address them.
	if _, err := r.live.SendTo(ctx, t1, "user:501", 77, "hello", engine.SendOptions{}); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("send before hearing from them: %v", err)
	}
	if err := r.lane.Store.SetBotOwner(ctx, t1, state.Owner{ID: 501, PairedAt: r.at()}); err != nil {
		t.Fatal(err)
	}
	alice := &tg.User{ID: 501, FirstName: "Alice"}
	alice.SetAccessHash(501*7 + 3)
	stranger := &tg.User{ID: 666, FirstName: "Mallory"}
	stranger.SetAccessHash(1)
	if err := gotd.KeepBotUpdateForTest(ctx, r.live, t1, &tg.Updates{Users: []tg.UserClass{alice, stranger}, Updates: []tg.UpdateClass{
		&tg.UpdateNewMessage{Message: &tg.Message{ID: 20, FromID: &tg.PeerUser{UserID: 501}, PeerID: &tg.PeerUser{UserID: 501}, Message: "menu?", Date: int(r.at().Unix())}},
		&tg.UpdateBotCallbackQuery{QueryID: 1, UserID: 501, Peer: &tg.PeerUser{UserID: 501}, MsgID: 21, Data: []byte("pick:a")},
		&tg.UpdateBotCallbackQuery{QueryID: 2, UserID: 666, Peer: &tg.PeerUser{UserID: 666}, MsgID: 22, Data: []byte("pick:b")},
	}}); err != nil {
		t.Fatal(err)
	}
	id, err := r.live.SendTo(ctx, t1, "user:501", 78, "here it is", engine.SendOptions{ReplyTo: 20,
		Buttons: [][]engine.OutButton{{{Text: "A", Data: "pick:a"}, {Text: "Docs", URL: "https://example.org"}}}})
	if err != nil || id == 0 {
		t.Fatalf("send: %d %v", id, err)
	}
	if got := r.conn.srv.LastText(501); got != "here it is" {
		t.Errorf("sent: %q", got)
	}
	kept, _ := shown(r.live.BotStore.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{}))
	if len(kept) != 2 || !kept[1].Out || kept[1].Text != "here it is" || kept[1].ReplyTo != 20 {
		t.Errorf("both sides kept: %+v", kept)
	}
	presses, err := r.live.BotStore.Presses(ctx, t1, "user:501", 0, 0)
	if err != nil || len(presses) != 1 || presses[0].Data != "pick:a" || presses[0].FromID != "user:501" {
		t.Errorf("the owner's press: %+v %v", presses, err)
	}
	if strange, _ := r.live.BotStore.Presses(ctx, t1, "user:666", 0, 0); len(strange) != 0 {
		t.Errorf("a stranger's press was kept: %+v", strange)
	}
	if r.live.BotUsername(t1) != "gramux_test_bot" {
		t.Errorf("username: %q", r.live.BotUsername(t1))
	}
}

func TestApprovalPressesGoToTheServiceAndAreNotKept(t *testing.T) {
	r := serveBot(t, &botConn{})
	r.live.BotStore = botstore.New(r.lane.DB, r.at)
	got := make(chan botstore.Press, 1)
	r.live.OnApprovalPress = func(_ context.Context, _ engine.Account, p botstore.Press) error { got <- p; return nil }
	testkit.Eventually(t, "the bot connected", func() bool {
		st, err := r.live.LoginStatus(ctx, t1)
		return err == nil && st.Reason == "not_paired"
	})
	r.lane.Store.SetBotOwner(ctx, t1, state.Owner{ID: 501, PairedAt: r.at()})
	alice := &tg.User{ID: 501, FirstName: "Alice"}
	alice.SetAccessHash(501*7 + 3)
	if err := gotd.KeepBotUpdateForTest(ctx, r.live, t1, &tg.Updates{Users: []tg.UserClass{alice}, Updates: []tg.UpdateClass{
		&tg.UpdateBotCallbackQuery{QueryID: 9, UserID: 501, Peer: &tg.PeerUser{UserID: 501}, MsgID: 30, Data: []byte("apv:y:abc:nonce")},
	}}); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-got:
		if p.Data != "apv:y:abc:nonce" || p.FromID != "user:501" {
			t.Errorf("hook got %+v", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the approval press did not reach the service")
	}
	if kept, _ := r.live.BotStore.Presses(ctx, t1, "user:501", 0, 0); len(kept) != 0 {
		t.Errorf("an approval press was kept where agents read: %+v", kept)
	}
}

func TestABotKeepsInlineQueriesAndGroupChanges(t *testing.T) {
	r := serveBot(t, &botConn{})
	r.live.BotStore = botstore.New(r.lane.DB, r.at)
	testkit.Eventually(t, "the bot connected", func() bool {
		st, err := r.live.LoginStatus(ctx, t1)
		return err == nil && st.Reason == "not_paired"
	})
	if err := r.lane.Store.SetBotOwner(ctx, t1, state.Owner{ID: 501, PairedAt: r.at()}); err != nil {
		t.Fatal(err)
	}
	alice := &tg.User{ID: 501, FirstName: "Alice"}
	stranger := &tg.User{ID: 666, FirstName: "Mallory"}
	u := &tg.Updates{Users: []tg.UserClass{alice, stranger}, Updates: []tg.UpdateClass{
		&tg.UpdateBotInlineQuery{QueryID: 77, UserID: 501, Query: "weather"},
		&tg.UpdateBotInlineQuery{QueryID: 78, UserID: 666, Query: "secrets"},
		&tg.UpdateChannelParticipant{ChannelID: 700, UserID: 666, NewParticipant: &tg.ChannelParticipant{UserID: 666}},
		&tg.UpdateBotChatInviteRequester{Peer: &tg.PeerChannel{ChannelID: 700}, UserID: 666, About: "let me in"},
	}}
	if err := gotd.KeepBotUpdateForTest(ctx, r.live, t1, u); err != nil {
		t.Fatal(err)
	}
	evs, err := r.live.BotStore.Events(ctx, t1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range evs {
		got = append(got, e.Kind+" "+e.Chat+" "+e.FromID+" "+e.Data+" "+e.QueryID)
	}
	want := []string{"inline_query  user:501 weather 77", "joined channel:700 user:666  ", "join_request channel:700 user:666 let me in "}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("events:\n%q\nwant\n%q", got, want)
	}
}

// pairingCode starts a bot that nobody owns and returns the code of its link.
func pairingCode(t *testing.T, r *botRig) string {
	t.Helper()
	testkit.Eventually(t, "the bot connected", func() bool {
		st, err := r.live.LoginStatus(ctx, t1)
		return err == nil && st.Reason == "not_paired"
	})
	st, err := r.live.StartLogin(ctx, t1)
	if err != nil || st.State != engine.LoginScan {
		t.Fatalf("pairing link: %+v %v", st, err)
	}
	return strings.TrimPrefix(st.URL, "https://t.me/gramux_test_bot?start=")
}

// says is a message to the bot from a person, in a chat.
func says(from int64, sender, peer tg.PeerClass, text string) tg.UpdatesClass {
	u := &tg.User{ID: from, FirstName: "Someone"}
	u.SetAccessHash(from*7 + 3)
	return &tg.Updates{Users: []tg.UserClass{u}, Updates: []tg.UpdateClass{
		&tg.UpdateNewMessage{Message: &tg.Message{ID: 1, FromID: sender, PeerID: peer, Message: text}}}}
}

// Who sees the code in a group, or reads it there, is not its owner.
func TestABotIsPairedInAPrivateChatOnly(t *testing.T) {
	r := serveBot(t, &botConn{})
	code := pairingCode(t, r)
	bob := &tg.PeerUser{UserID: 502}
	for name, u := range map[string]tg.UpdatesClass{
		"a group":                            says(502, bob, &tg.PeerChat{ChatID: 601}, "/start "+code),
		"a supergroup":                       says(502, bob, &tg.PeerChannel{ChannelID: 701}, "/start "+code),
		"a chat with another person":         says(502, bob, &tg.PeerUser{UserID: 501}, "/start "+code),
		"a message in the name of a channel": says(502, &tg.PeerChannel{ChannelID: 701}, &tg.PeerUser{UserID: 502}, "/start "+code),
	} {
		_ = r.live.Updates(t1).Handle(ctx, u)
		if o, paired, _ := r.lane.Store.BotOwner(ctx, t1); paired {
			t.Fatalf("paired with %d by %s", o.ID, name)
		}
	}
	// Neither those nor a wrong code use the code up.
	_ = r.live.Updates(t1).Handle(ctx, says(502, nil, bob, "/start "+code+"x"))
	_ = r.live.Updates(t1).Handle(ctx, says(501, nil, &tg.PeerUser{UserID: 501}, "/start "+code))
	if o, paired, _ := r.lane.Store.BotOwner(ctx, t1); !paired || o.ID != 501 {
		t.Errorf("the owner in private: %+v %v", o, paired)
	}
}

func TestOfTwoPeopleWithTheCodeOneIsPaired(t *testing.T) {
	for range 5 {
		r := serveBot(t, &botConn{})
		code := pairingCode(t, r)
		var ready, wg sync.WaitGroup
		ready.Add(2)
		for _, id := range []int64{501, 502} {
			wg.Go(func() {
				ready.Done()
				ready.Wait()
				_ = r.live.Updates(t1).Handle(ctx, says(id, nil, &tg.PeerUser{UserID: id}, "/start "+code))
			})
		}
		wg.Wait()
		o, paired, err := r.lane.Store.BotOwner(ctx, t1)
		if err != nil || !paired {
			t.Fatalf("nobody is paired: %v", err)
		}
		for _, id := range []int64{501, 502} {
			if told := strings.Contains(r.conn.srv.LastText(id), "Paired with Gramux"); told != (o.ID == id) {
				t.Errorf("user %d is the owner, and user %d was told %v", o.ID, id, told)
			}
		}
	}
}

// A code that was made while someone else paired does not take the bot from
// them.
func TestAPairedBotKeepsItsOwner(t *testing.T) {
	r := serveBot(t, &botConn{})
	code := pairingCode(t, r)
	if err := r.lane.Store.SetBotOwner(ctx, t1, state.Owner{ID: 501, PairedAt: r.at()}); err != nil {
		t.Fatal(err)
	}
	_ = r.live.Updates(t1).Handle(ctx, says(502, nil, &tg.PeerUser{UserID: 502}, "/start "+code))
	if o, _, _ := r.lane.Store.BotOwner(ctx, t1); o.ID != 501 {
		t.Errorf("the owner is now %d", o.ID)
	}
	if got := r.conn.srv.LastText(502); strings.Contains(got, "Paired") {
		t.Errorf("another person was told %q", got)
	}
}

// Message numbers outside channels are shared by all of a bot's chats, and
// what is in one of them says nothing about the others. The bot deletes only
// what it is on record to have sent there.
func TestABotDeletesOnlyWhatItSentToTheChat(t *testing.T) {
	r := serveBot(t, &botConn{})
	r.live.BotStore = botstore.New(r.lane.DB, r.at)
	testkit.Eventually(t, "the bot connected", func() bool { return r.live.BotUsername(t1) != "" })
	if err := r.lane.Store.SetBotOwner(ctx, t1, state.Owner{ID: 501, PairedAt: r.at()}); err != nil {
		t.Fatal(err)
	}
	alice := &tg.User{ID: 501, FirstName: "Alice"}
	alice.SetAccessHash(501*7 + 3)
	group := &tg.Channel{ID: 1777, Title: "Big", Megagroup: true, Photo: &tg.ChatPhotoEmpty{}}
	group.SetAccessHash(5)
	if err := gotd.KeepBotUpdateForTest(ctx, r.live, t1, &tg.Updates{Users: []tg.UserClass{alice}, Chats: []tg.ChatClass{&tg.Chat{ID: 601, Title: "Family"}, group}, Updates: []tg.UpdateClass{
		&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 22, FromID: &tg.PeerUser{UserID: 501}, PeerID: &tg.PeerChannel{ChannelID: 1777}, Message: "/menu", Date: int(r.at().Unix())}},
		&tg.UpdateNewMessage{Message: &tg.Message{ID: 20, FromID: &tg.PeerUser{UserID: 501}, PeerID: &tg.PeerUser{UserID: 501}, Message: "hi", Date: int(r.at().Unix())}},
		&tg.UpdateNewMessage{Message: &tg.Message{ID: 21, FromID: &tg.PeerUser{UserID: 501}, PeerID: &tg.PeerChat{ChatID: 601}, Message: "/menu", Date: int(r.at().Unix())}},
	}}); err != nil {
		t.Fatal(err)
	}
	send := func(chat string, random int64) int {
		t.Helper()
		id, err := r.live.SendTo(ctx, t1, chat, random, "card", engine.SendOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	// An administrator bot could delete anyone's messages in a large group.
	if err := r.live.DeleteMessages(ctx, t1, "channel:1777", []int{22}); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("a member's message in a large group: %v", err)
	}
	mine, second, elsewhere := send("user:501", 70), send("user:501", 71), send("chat:601", 72)
	for name, ids := range map[string][]int{
		"the owner's message":            {20},
		"one it never saw":               {9999},
		"its own of another chat":        {elsewhere},
		"its own and one of the owner's": {mine, 20},
	} {
		if err := r.live.DeleteMessages(ctx, t1, "user:501", ids); !errors.Is(err, engine.ErrRejected) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := r.conn.srv.Calls()["delete"]; n != 0 {
		t.Fatalf("%d messages were deleted", n)
	}
	if err := r.live.DeleteMessages(ctx, t1, "user:501", []int{mine, second}); err != nil {
		t.Errorf("its own: %v", err)
	}
	if err := r.live.DeleteMessages(ctx, t1, "user:501", []int{mine}); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("one that is deleted already: %v", err)
	}
}

// The number at the start of a token says which user a bot is, also before it
// ever connected.
func TestABotsIDIsKnownFromItsToken(t *testing.T) {
	token := filepath.Join(t.TempDir(), "bot.token")
	if err := os.WriteFile(token, []byte(botToken), 0o600); err != nil {
		t.Fatal(err)
	}
	gone := engine.Account{Tenant: "T1", User: "gone"}
	l := &gotd.Live{Bots: map[engine.Account]gotd.BotAccount{t1: {TokenFile: token}, gone: {TokenFile: token + ".gone"}}}
	if got := l.BotID(t1); got != 900 {
		t.Errorf("the bot is %d", got)
	}
	if got := l.BotID(gone); got != 0 {
		t.Errorf("a bot without its token is %d", got)
	}
}

// A bot changes and reacts to a message only in the chat that it is in.
func TestABotChangesAMessageOnlyInItsChat(t *testing.T) {
	r := serveBot(t, &botConn{})
	r.live.BotStore = botstore.New(r.lane.DB, r.at)
	testkit.Eventually(t, "the bot connected", func() bool { return r.live.BotUsername(t1) != "" })
	if err := r.lane.Store.SetBotOwner(ctx, t1, state.Owner{ID: 501, PairedAt: r.at()}); err != nil {
		t.Fatal(err)
	}
	alice := &tg.User{ID: 501, FirstName: "Alice"}
	alice.SetAccessHash(501*7 + 3)
	if err := gotd.KeepBotUpdateForTest(ctx, r.live, t1, &tg.Updates{Users: []tg.UserClass{alice}, Chats: []tg.ChatClass{&tg.Chat{ID: 601, Title: "Family"}}, Updates: []tg.UpdateClass{
		&tg.UpdateNewMessage{Message: &tg.Message{ID: 20, FromID: &tg.PeerUser{UserID: 501}, PeerID: &tg.PeerUser{UserID: 501}, Message: "hi", Date: int(r.at().Unix())}},
		&tg.UpdateNewMessage{Message: &tg.Message{ID: 21, FromID: &tg.PeerUser{UserID: 501}, PeerID: &tg.PeerChat{ChatID: 601}, Message: "/menu", Date: int(r.at().Unix())}},
	}}); err != nil {
		t.Fatal(err)
	}
	card, err := r.live.SendTo(ctx, t1, "user:501", 70, "card", engine.SendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// What is not on record is asked about.
	asked := 0
	script.Answer(r.conn.srv, func(req *tg.MessagesGetMessagesRequest) (*tg.MessagesMessages, error) {
		asked++
		id := req.ID[0].(*tg.InputMessageID).ID
		if id == card || id == 88 {
			return &tg.MessagesMessages{Messages: []tg.MessageClass{&tg.Message{ID: id, PeerID: &tg.PeerUser{UserID: 501}}}}, nil
		}
		return &tg.MessagesMessages{Messages: []tg.MessageClass{&tg.MessageEmpty{ID: id}}}, nil
	})
	if err := r.live.BotEdit(ctx, t1, "chat:601", card, "changed", nil, nil); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("the owner's card by the name of another chat: %v", err)
	}
	if err := r.live.React(ctx, t1, "chat:601", 20, "👍"); !errors.Is(err, engine.ErrNotFound) || asked != 2 {
		t.Errorf("a reaction by the name of another chat: %v, asked %d times", err, asked)
	}
	if err := r.live.BotEdit(ctx, t1, "user:501", card, "changed", nil, nil); err != nil || asked != 2 {
		t.Errorf("in its chat: %v, asked %d times", err, asked)
	}
	// One from before the records began passes the check. This server never had
	// it, so it is the edit itself that fails.
	if err := r.live.BotEdit(ctx, t1, "user:501", 88, "changed", nil, nil); err == nil || !strings.Contains(err.Error(), "MESSAGE_ID_INVALID") || asked != 3 {
		t.Errorf("an old one: %v, asked %d times", err, asked)
	}
}

// botBatch is a message and a press of everyone kind in a group of the bot's.
func botBatch(at time.Time) *tg.Updates {
	alice := &tg.User{ID: 501, FirstName: "Alice"}
	group := &tg.Channel{ID: 701, Title: "G", Megagroup: true}
	in := func(id int, text string) *tg.UpdateNewChannelMessage {
		return &tg.UpdateNewChannelMessage{Message: &tg.Message{ID: id, PeerID: &tg.PeerChannel{ChannelID: 701}, Message: text, Date: int(at.Unix())}}
	}
	return &tg.Updates{Users: []tg.UserClass{alice}, Chats: []tg.ChatClass{group}, Updates: []tg.UpdateClass{
		in(5, "secret"), &tg.UpdateDeleteChannelMessages{ChannelID: 701, Messages: []int{5}}, in(6, "hello"),
		&tg.UpdateBotCallbackQuery{QueryID: 9, UserID: 501, Peer: &tg.PeerUser{UserID: 501}, MsgID: 30, Data: []byte("pick:a")},
		&tg.UpdateBotInlineQuery{QueryID: 77, UserID: 501, Query: "we"}, &tg.UpdateBotInlineQuery{QueryID: 78, UserID: 501, Query: "weather"},
		&tg.UpdateChannelParticipant{ChannelID: 701, UserID: 501, Date: 5, Qts: 3, NewParticipant: &tg.ChannelParticipant{UserID: 501}},
	}}
}

func TestABatchIsStoredOnceAndInItsOrder(t *testing.T) {
	r := serveBot(t, &botConn{})
	store := botstore.New(r.lane.DB, r.at)
	r.live.BotStore = store
	if err := r.lane.Store.SetBotOwner(ctx, t1, state.Owner{ID: 501, PairedAt: r.at()}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := gotd.KeepBotUpdateForTest(ctx, r.live, t1, botBatch(r.at())); err != nil {
			t.Fatal(err)
		}
		ms, err := shown(store.ChatHistory(ctx, t1, "channel:701", engine.HistoryQuery{}))
		if err != nil || len(ms) != 1 || ms[0].Text != "hello" {
			t.Errorf("messages: %+v %v", ms, err)
		}
		presses, _ := store.Presses(ctx, t1, "user:501", 0, 0)
		events, _ := store.Events(ctx, t1, 0, 0)
		if len(presses) != 1 || len(events) != 3 {
			t.Errorf("%d presses and %d events, want 1 and 3", len(presses), len(events))
		}
	}
}

// What cannot be stored, or not be judged, is brought again by Telegram: the
// checkpoint stays before it.
func TestABotsCheckpointDoesNotPassWhatWasNotStored(t *testing.T) {
	for name, table := range map[string]string{"a storage error": "bot_message", "a failed look for the owner": "bot_owner"} {
		r := serveBot(t, &botConn{})
		r.live.BotStore = botstore.New(r.lane.DB, r.at)
		if _, err := r.lane.DB.ExecContext(ctx, "DROP TABLE "+table); err != nil {
			t.Fatal(err)
		}
		u := &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateNewMessage{Message: &tg.Message{ID: 1, PeerID: &tg.PeerUser{UserID: 501}, Message: "hi"}}}}
		if name == "a storage error" {
			u = botBatch(r.at())
		}
		if err := gotd.HandleBotUpdateForTest(ctx, r.live, t1, u); err == nil {
			t.Errorf("%s: the update passed", name)
		}
	}
}

// A press that the service does not take now is there at the next start.
func TestAnApprovalPressWaitsUntilItIsTaken(t *testing.T) {
	r := serveBot(t, &botConn{})
	store := botstore.New(r.lane.DB, r.at)
	r.live.BotStore = store
	asked := make(chan struct{}, 1)
	r.live.OnApprovalPress = func(context.Context, engine.Account, botstore.Press) error {
		asked <- struct{}{}
		return engine.ErrStopping
	}
	if err := r.lane.Store.SetBotOwner(ctx, t1, state.Owner{ID: 501, PairedAt: r.at()}); err != nil {
		t.Fatal(err)
	}
	if err := gotd.KeepBotUpdateForTest(ctx, r.live, t1, &tg.Updates{Updates: []tg.UpdateClass{
		&tg.UpdateBotCallbackQuery{QueryID: 9, UserID: 501, Peer: &tg.PeerUser{UserID: 501}, MsgID: 30, Data: []byte("apv:y:abc:nonce")}}}); err != nil {
		t.Fatal(err)
	}
	<-asked
	if left, err := store.Approvals(ctx, t1); err != nil || len(left) != 1 || left[0].Data != "apv:y:abc:nonce" {
		t.Errorf("waiting: %+v %v", left, err)
	}
}

func TestABotsFirstCheckpointKeepsMessagesReceivedDuringLogin(t *testing.T) {
	r := serveBot(t, &botConn{}, func(r *botRig) {
		r.live.BotStore = botstore.New(r.lane.DB, r.at)
		if err := r.lane.Store.SetBotOwner(ctx, t1, state.Owner{ID: 501, PairedAt: r.at()}); err != nil {
			t.Fatal(err)
		}
		push := r.live.Updates(t1)
		script.Answer(r.conn.srv, func(*tg.UpdatesGetStateRequest) (*tg.UpdatesState, error) {
			u := start("during login").(*tg.Updates)
			m := u.Updates[0].(*tg.UpdateNewMessage)
			m.Pts, m.PtsCount = 1, 1
			if err := push.Handle(ctx, u); err != nil {
				return nil, err
			}
			if err := push.Handle(ctx, &tg.UpdateShortMessage{UserID: 502, ID: 2, Message: "stranger", Pts: 2, PtsCount: 1}); err != nil {
				return nil, err
			}
			return &tg.UpdatesState{Pts: 2, Date: 1}, nil
		})
	})
	testkit.Eventually(t, "the bot connected", func() bool { return r.live.BotUsername(t1) != "" })
	ms, err := shown(r.live.BotStore.ChatHistory(ctx, t1, "user:501", engine.HistoryQuery{}))
	if err != nil || len(ms) != 1 || ms[0].Text != "during login" {
		t.Errorf("first messages: %+v %v", ms, err)
	}
	if ok, err := r.live.BotStore.Seen(ctx, t1, "user:502", 2); ok || err != nil {
		t.Errorf("a stranger: %v %v", ok, err)
	}
	if _, found, err := r.lane.Store.GetUserAccessHash(ctx, 900, 501); !found || err != nil {
		t.Errorf("cannot answer: %v %v", found, err)
	}
}

func TestABotKeepsWhatTelegramReturnsWithAChannelGap(t *testing.T) {
	r := serveBot(t, &botConn{}, func(r *botRig) {
		r.live.BotStore = botstore.New(r.lane.DB, r.at)
		if err := r.lane.Store.SetChannelAccessHash(ctx, 900, 701, 701*7+3); err != nil {
			t.Fatal(err)
		}
		if err := r.lane.Store.SetChannelPts(ctx, 900, 701, 50); err != nil {
			t.Fatal(err)
		}
		r.conn.srv.ChannelTooLong(701, 4)
	})
	testkit.Eventually(t, "channel checkpoint", func() bool {
		pts, _, _ := r.lane.Store.GetChannelPts(ctx, 900, 701)
		return pts == 54
	})
	if ok, err := r.live.BotStore.Seen(ctx, t1, "channel:701", 15); !ok || err != nil {
		t.Fatalf("the checkpoint passed the last message: %v %v", ok, err)
	}
	// An overlapping live batch must leave a single copy.
	if err := gotd.KeepBotUpdateForTest(ctx, r.live, t1, &tg.Updates{Updates: []tg.UpdateClass{
		&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 15, PeerID: &tg.PeerChannel{ChannelID: 701}, Message: "missed"}},
	}}); err != nil {
		t.Fatal(err)
	}
	ms, err := shown(r.live.BotStore.ChatHistory(ctx, t1, "channel:701", engine.HistoryQuery{}))
	if err != nil || len(ms) != 1 || ms[0].Text != "missed" {
		t.Errorf("messages: %+v %v", ms, err)
	}
	events, err := r.live.BotStore.Events(ctx, t1, 0, 0)
	if err != nil || len(events) != 1 || events[0].Kind != "update_gap" || events[0].Chat != "channel:701" {
		t.Errorf("gap: %+v %v", events, err)
	}
}

func TestABotStopsBeforeAdvancingPastAFailedDeletionRecord(t *testing.T) {
	r := serveBot(t, &botConn{}, func(r *botRig) {
		r.live.BotStore = botstore.New(r.lane.DB, r.at)
	})
	testkit.Eventually(t, "the bot connected", func() bool { return r.live.BotUsername(t1) != "" })
	if err := r.live.BotStore.Keep(ctx, t1, []botstore.Incoming{{Chat: "chat:601", Msg: engine.ChatMessage{ID: 12, Out: true}}}); err != nil {
		t.Fatal(err)
	}
	before, _, err := r.lane.Store.GetState(ctx, 900)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.lane.DB.ExecContext(ctx, "DROP TABLE bot_deleted"); err != nil {
		t.Fatal(err)
	}
	if err := r.live.DeleteMessages(ctx, t1, "chat:601", []int{12}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-r.done:
		r.done <- err
		if err == nil || !strings.Contains(err.Error(), "bot_deleted") {
			t.Fatalf("the connection ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the bot kept taking updates")
	}
	if after, _, err := r.lane.Store.GetState(ctx, 900); err != nil || after.Pts != before.Pts {
		t.Errorf("checkpoint %d became %d: %v", before.Pts, after.Pts, err)
	}
}

func TestABotRecordsAnAcceptedDeletionWhenTheCallerLeaves(t *testing.T) {
	r := serveBot(t, &botConn{}, func(r *botRig) {
		r.live.BotStore = botstore.New(r.lane.DB, r.at)
	})
	testkit.Eventually(t, "the bot connected", func() bool { return r.live.BotUsername(t1) != "" })
	if err := r.live.BotStore.Keep(ctx, t1, []botstore.Incoming{{Chat: "chat:601", Msg: engine.ChatMessage{ID: 12, Out: true}}}); err != nil {
		t.Fatal(err)
	}
	caller, cancel := context.WithCancel(ctx)
	defer cancel()
	script.Answer(r.conn.srv, func(*tg.MessagesDeleteMessagesRequest) (*tg.MessagesAffectedMessages, error) {
		cancel()
		return &tg.MessagesAffectedMessages{Pts: 2, PtsCount: 1}, nil
	})
	_ = r.live.DeleteMessages(caller, t1, "chat:601", []int{12})
	testkit.Eventually(t, "the accepted deletion to be kept", func() bool {
		seen, err := r.live.BotStore.Seen(ctx, t1, "chat:601", 12)
		return err == nil && !seen
	})
}

func TestBotKeepsPushesEvenWhenFirstSnapshotFails(t *testing.T) {
	r := serveBot(t, &botConn{}, func(r *botRig) {
		r.live.BotStore = botstore.New(r.lane.DB, r.at)
		push := r.live.Updates(t1)
		script.Answer(r.conn.srv, func(*tg.UpdatesGetStateRequest) (*tg.UpdatesState, error) {
			u := &tg.UpdateShortChatMessage{ChatID: 601, FromID: 501, ID: 5, Message: "during login", Pts: 1, PtsCount: 1}
			if err := push.Handle(ctx, u); err != nil {
				return nil, err
			}
			return nil, errors.New("lost state reply")
		})
	})
	select {
	case err := <-r.done:
		r.done <- err
		if err == nil || !strings.Contains(err.Error(), "lost state reply") {
			t.Fatalf("snapshot: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bot failed to stop")
	}
	if ok, err := r.live.BotStore.Seen(ctx, t1, "chat:601", 5); !ok || err != nil {
		t.Errorf("message lost: %v %v", ok, err)
	}
	if _, found, err := r.lane.Store.GetState(ctx, 900); found || err != nil {
		t.Errorf("unexpected checkpoint: %v %v", found, err)
	}
}

func TestBotRecoversAChannelFirstSeenDuringLogin(t *testing.T) {
	r := serveBot(t, &botConn{}, func(r *botRig) {
		r.live.BotStore = botstore.New(r.lane.DB, r.at)
		push := r.live.Updates(t1)
		// The first message is in the startup buffer. The second is
		// available only through the channel's own difference.
		r.conn.srv.GroupWrites(701, "first")
		r.conn.srv.GroupWrites(701, "missed")
		script.Answer(r.conn.srv, func(*tg.UpdatesGetStateRequest) (*tg.UpdatesState, error) {
			group := &tg.Channel{ID: 701, Title: "G", Megagroup: true}
			group.SetAccessHash(701*7 + 3)
			u := &tg.UpdatesCombined{Chats: []tg.ChatClass{group}, Updates: []tg.UpdateClass{
				&tg.UpdateNewChannelMessage{Pts: 51, PtsCount: 1, Message: &tg.Message{ID: 12, PeerID: &tg.PeerChannel{ChannelID: 701}, Message: "first"}},
			}}
			return &tg.UpdatesState{Pts: 1, Date: 1}, push.Handle(ctx, u)
		})
	})
	testkit.Eventually(t, "channel recovery", func() bool {
		pts, _, _ := r.lane.Store.GetChannelPts(ctx, 900, 701)
		return pts == 52
	})
	ms, err := shown(r.live.BotStore.ChatHistory(ctx, t1, "channel:701", engine.HistoryQuery{}))
	if err != nil || len(ms) != 2 || ms[0].Text != "first" || ms[1].Text != "missed" {
		t.Errorf("channel messages: %+v %v", ms, err)
	}
}

func TestBotStartupBoundsTheQueueBeforeIdentityIsKnown(t *testing.T) {
	r := serveBot(t, &botConn{}, func(r *botRig) {
		r.live.BotStore = botstore.New(r.lane.DB, r.at)
		push := r.live.Updates(t1)
		for range 1025 {
			if err := push.Handle(ctx, &tg.UpdatesTooLong{}); err != nil {
				t.Fatal(err)
			}
		}
		script.Answer(r.conn.srv, func(*tg.UpdatesGetStateRequest) (*tg.UpdatesState, error) {
			u := &tg.UpdateShortChatMessage{ChatID: 601, FromID: 501, ID: 8, Message: "after burst", Pts: 1, PtsCount: 1}
			return &tg.UpdatesState{Pts: 1, Date: 1}, push.Handle(ctx, u)
		})
	})
	testkit.Eventually(t, "connected after burst", func() bool { return r.live.BotUsername(t1) != "" })
	events, err := r.live.BotStore.Events(ctx, t1, 0, 0)
	if err != nil || len(events) != 1 || events[0].Kind != "update_gap" {
		t.Errorf("missing startup gap: %v %v", events, err)
	}
	if ok, err := r.live.BotStore.Seen(ctx, t1, "chat:601", 8); !ok || err != nil {
		t.Errorf("message after burst: %v %v", ok, err)
	}
}

func TestBotKeepsPushBeforeServe(t *testing.T) {
	r := serveBot(t, &botConn{signedIn: true}, func(r *botRig) {
		r.live.BotStore = botstore.New(r.lane.DB, r.at)
		u := &tg.UpdateShortChatMessage{ChatID: 601, FromID: 501, ID: 6, Message: "already subscribed", Pts: 1, PtsCount: 1}
		if err := r.live.Updates(t1).Handle(ctx, u); err != nil {
			t.Fatal(err)
		}
	})
	testkit.Eventually(t, "bot connected", func() bool { return r.live.BotUsername(t1) != "" })
	if ok, err := r.live.BotStore.Seen(ctx, t1, "chat:601", 6); !ok || err != nil {
		t.Errorf("push before Serve: %v %v", ok, err)
	}
}

func TestBotTakesEarlyApprovalOnlyOnceItCanEditTheCard(t *testing.T) {
	taken := make(chan string, 2)
	r := serveBot(t, &botConn{}, func(r *botRig) {
		r.live.BotStore = botstore.New(r.lane.DB, r.at)
		if err := r.lane.Store.SetBotOwner(ctx, t1, state.Owner{ID: 501, PairedAt: r.at()}); err != nil {
			t.Fatal(err)
		}
		r.live.Go = func(_ string, run func(context.Context)) error { run(ctx); return nil }
		r.live.OnApprovalPress = func(context.Context, engine.Account, botstore.Press) error {
			taken <- r.live.BotUsername(t1)
			return nil
		}
		push := r.live.Updates(t1)
		u := &tg.UpdateShort{Update: &tg.UpdateBotCallbackQuery{
			QueryID: 9, UserID: 501, Peer: &tg.PeerUser{UserID: 501}, MsgID: 30, Data: []byte("apv:y:abc:nonce"),
		}}
		if err := push.Handle(ctx, u); err != nil {
			t.Fatal(err)
		}
	})
	select {
	case name := <-taken:
		if name == "" {
			t.Fatal("handled before bot connected")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("press never handled")
	}
	testkit.Eventually(t, "press settled", func() bool {
		left, err := r.live.BotStore.Approvals(ctx, t1)
		return err == nil && len(left) == 0
	})
	if len(taken) != 0 {
		t.Error("press handled twice")
	}
}

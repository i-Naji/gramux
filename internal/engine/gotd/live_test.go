package gotd_test

import (
	"context"
	"crypto/rand"
	"errors"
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
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
	"github.com/i-Naji/gramux/internal/testkit"
)

// scriptedConn is one connection to the scripted Telegram. It answers the
// login-token request itself and leaves everything else to the script.
type scriptedConn struct {
	srv *script.Server

	mu       sync.Mutex
	signedIn bool
	scanned  bool
	lost     string // why there is no authorization, in Telegram's words
	revoked  bool   // the owner ended this session from another device
	user     int64  // who signs in; 0 is user 1
	kept     int    // how often the account was found to be the right user
	dropped  int    // how often a login was ended again
	keepErr  error
	asked    int    // how often the account was asked who it is
	onExport func() // runs as Telegram says who signed in
	// logOutErr is what happens to a request to sign out instead of an answer.
	logOutErr error
}

func (c *scriptedConn) Keep(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.kept++
	return c.keepErr
}

func (c *scriptedConn) Drop(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropped++
	c.signedIn, c.scanned = false, false
	return nil
}

func (c *scriptedConn) who() int64 { return max(c.user, 1) }

func (c *scriptedConn) counts() (kept, dropped int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.kept, c.dropped
}

func (c *scriptedConn) Invoke(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.revoked {
		return tgerr.New(401, "AUTH_KEY_UNREGISTERED")
	}
	if _, ok := in.(*tg.AuthLogOutRequest); ok {
		if c.logOutErr != nil {
			return c.logOutErr
		}
		c.signedIn = false
		var b bin.Buffer
		if err := (&tg.AuthLoggedOut{}).Encode(&b); err != nil {
			return err
		}
		return out.Decode(&b)
	}
	var answer bin.Encoder
	switch in := in.(type) {
	case *tg.AuthSendCodeRequest:
		answer = &tg.AuthSentCode{Type: &tg.AuthSentCodeTypeApp{Length: 5}, PhoneCodeHash: "h"}
	case *tg.AuthSignInRequest:
		if in.PhoneCode != "12345" || in.PhoneCodeHash != "h" {
			return tgerr.New(400, "PHONE_CODE_INVALID")
		}
		c.signedIn = true
		answer = &tg.AuthAuthorization{User: &tg.User{ID: c.who()}}
	}
	if answer != nil {
		var b bin.Buffer
		if err := answer.Encode(&b); err != nil {
			return err
		}
		return out.Decode(&b)
	}
	if _, ok := in.(*tg.AuthExportLoginTokenRequest); !ok {
		return c.srv.Invoke(ctx, in, out)
	}
	var resp bin.Encoder = &tg.AuthLoginToken{Expires: int(time.Now().Add(30 * time.Second).Unix()), Token: []byte("code")}
	if c.scanned {
		c.signedIn = true
		if c.onExport != nil {
			c.onExport()
		}
		resp = &tg.AuthLoginTokenSuccess{Authorization: &tg.AuthAuthorization{User: &tg.User{ID: c.who()}}}
	}
	var b bin.Buffer
	if err := resp.Encode(&b); err != nil {
		return err
	}
	return out.Decode(&b)
}

func (c *scriptedConn) API() *tg.Client { return tg.NewClient(c) }
func (c *scriptedConn) QR() qrlogin.QR  { return qrlogin.NewQR(c.API(), 1, "hash", qrlogin.Options{}) }
func (c *scriptedConn) Status(context.Context) (*auth.Status, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked++
	if c.lost != "" {
		return nil, tgerr.New(401, c.lost)
	}
	if !c.signedIn {
		return &auth.Status{}, nil
	}
	me := &tg.User{ID: c.who(), Self: true}
	me.SetAccessHash(77)
	return &auth.Status{Authorized: true, User: me}, nil
}
func (c *scriptedConn) Auth() *auth.Client { return auth.NewClient(c.API(), rand.Reader, 1, "hash") }
func (c *scriptedConn) Password(context.Context, string) (*tg.AuthAuthorization, error) {
	return nil, errors.New("the scripted account has no password")
}
func (c *scriptedConn) Bot(context.Context, string) (*tg.AuthAuthorization, error) {
	return nil, errors.New("the scripted account is not a bot")
}

type liveRig struct {
	live *gotd.Live
	conn *scriptedConn
	lane *script.Lane
	stop context.CancelFunc
	done chan error
}

// serve runs one connection of T1/U1 until the test ends or stop is called.
func serve(t *testing.T, signedIn bool) *liveRig {
	t.Helper()
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	r := &liveRig{
		lane: l, conn: &scriptedConn{srv: l.Servers[t1], signedIn: signedIn}, done: make(chan error, 1),
		live: &gotd.Live{Store: l.Store, Engine: gotd.New(), Now: time.Now},
	}
	run, cancel := context.WithCancel(ctx)
	r.stop = cancel
	go func() { r.done <- r.live.Serve(run, t1, r.conn) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(5 * time.Second):
			t.Error("the connection did not end")
		}
	})
	return r
}

func (r *liveRig) usable() bool {
	_, err := r.live.Engine.Resolve(ctx, t1, "@a_channel")
	return err == nil
}

func TestASignedInConnectionServesTheAccountUntilItEnds(t *testing.T) {
	r := serve(t, true)
	testkit.Eventually(t, "the account became usable", r.usable)
	if st, err := r.live.LoginStatus(ctx, t1); err != nil || st.State != engine.LoginDone {
		t.Errorf("login status: %+v %v", st, err)
	}
	if st, err := r.live.StartLogin(ctx, t1); err != nil || st.State != engine.LoginDone || st.URL != "" {
		t.Errorf("start login on a connected account: %+v %v", st, err)
	}
	page, err := r.live.Engine.History(ctx, t1, "@a_channel", "")
	if err != nil || len(page.Messages) == 0 {
		t.Fatalf("history: %+v %v", page, err)
	}

	r.stop()
	if err := <-r.done; !errors.Is(err, context.Canceled) {
		t.Errorf("serve ended with %v", err)
	}
	r.done <- nil
	if _, err := r.live.Engine.Resolve(ctx, t1, "@a_channel"); !errors.Is(err, engine.ErrNotAuthorized) {
		t.Errorf("after the connection ended: %v, want ErrNotAuthorized", err)
	}
	if st, _ := r.live.LoginStatus(ctx, t1); st.State != engine.LoginNone || st.Reason != "connecting" {
		t.Errorf("login status without a connection: %+v", st)
	}
}

func TestAnAccountIsUnusableUntilItsOwnerScansTheCode(t *testing.T) {
	r := serve(t, false)
	testkit.Eventually(t, "the login is ready", func() bool {
		st, _ := r.live.LoginStatus(ctx, t1)
		return st.Reason != "connecting"
	})
	if r.usable() {
		t.Fatal("an account nobody signed in is usable")
	}
	st, err := r.live.StartLogin(ctx, t1)
	if err != nil || st.State != engine.LoginScan || !strings.HasPrefix(st.URL, "tg://login?token=") {
		t.Fatalf("start login: %+v %v", st, err)
	}
	if calls := r.lane.Servers[t1].Calls(); len(calls) != 0 {
		t.Errorf("requests before the account was signed in: %v", calls)
	}

	// The owner scans; Telegram pushes the notice on the same connection.
	r.conn.mu.Lock()
	r.conn.scanned = true
	r.conn.mu.Unlock()
	if err := r.live.Updates(t1).Handle(ctx, &tg.UpdateShort{Update: &tg.UpdateLoginToken{}}); err != nil {
		t.Fatal(err)
	}
	testkit.Eventually(t, "the account became usable after the scan", r.usable)
	if st, _ := r.live.LoginStatus(ctx, t1); st.State != engine.LoginDone {
		t.Errorf("login status after the scan: %+v", st)
	}
}

func TestLoginIsOnlyForAccountsThisInstanceRuns(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	live := &gotd.Live{Store: l.Store, Engine: gotd.New(), Now: time.Now}
	if _, err := live.StartLogin(ctx, t1); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("login for an account that was never started: %v", err)
	}
	live.Updates(t1)
	st, err := live.StartLogin(ctx, t1)
	if err != nil || st.State != engine.LoginNone || st.Reason != "connecting" {
		t.Errorf("login before the connection is up: %+v %v", st, err)
	}
	if _, err := live.SubmitPassword(ctx, t1, "x"); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("password before the connection is up: %v", err)
	}
}

// The live connection's calls pass the account's guard: a long flood wait is
// said at once and Telegram is not asked again while it lasts.
func TestALiveConnectionPacesItsCalls(t *testing.T) {
	r := serve(t, true)
	testkit.Eventually(t, "the account became usable", r.usable)
	srv := r.lane.Servers[t1]
	srv.Fault(tg.MessagesGetHistoryRequestTypeID, tgerr.New(420, "FLOOD_WAIT_120"), 1)
	for i := range 2 {
		_, err := r.live.Engine.History(ctx, t1, "@a_channel", "")
		if f, ok := floodOf(err); !ok || f.Wait < 115*time.Second {
			t.Fatalf("call %d during the wait: %v", i+1, err)
		}
	}
	if n := srv.Calls()["history:A"]; n != 0 {
		t.Errorf("Telegram answered %d reads during its wait", n)
	}
}

// Telegram ends a session with a 401 when the owner does it from another
// device, and with a 406 when one key is used from two places. The connection
// must end, so that the account reads as not connected and a new code can be
// asked for.
func TestASessionThatTelegramEndedEndsTheConnection(t *testing.T) {
	for name, end := range map[string]func(*liveRig){
		"revoked": func(r *liveRig) {
			r.conn.mu.Lock()
			defer r.conn.mu.Unlock()
			r.conn.revoked = true
		},
		"used twice": func(r *liveRig) {
			r.lane.Servers[t1].Fault(tg.MessagesGetHistoryRequestTypeID, tgerr.New(406, "AUTH_KEY_DUPLICATED"), 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := serve(t, true)
			testkit.Eventually(t, "the account became usable", r.usable)
			end(r)
			if _, err := r.live.Engine.History(ctx, t1, "@a_channel", ""); !errors.Is(err, engine.ErrNotAuthorized) {
				t.Fatalf("a call: %v, want ErrNotAuthorized", err)
			}
			select {
			case err := <-r.done:
				if !errors.Is(err, engine.ErrNotAuthorized) {
					t.Errorf("the connection ended with %v", err)
				}
				r.done <- nil
			case <-time.After(5 * time.Second):
				t.Fatal("the connection stayed up")
			}
			if st, _ := r.live.LoginStatus(ctx, t1); st.State == engine.LoginDone {
				t.Errorf("login status afterwards: %+v", st)
			}
		})
	}
}

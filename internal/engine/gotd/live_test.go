package gotd_test

import (
	"context"
	"errors"
	"path/filepath"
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
)

// scriptedConn is one connection to the scripted Telegram. It answers the
// login-token request itself and leaves everything else to the script.
type scriptedConn struct {
	srv *script.Server

	mu       sync.Mutex
	signedIn bool
	scanned  bool
	revoked  bool // the owner ended this session from another device
}

func (c *scriptedConn) Invoke(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.revoked {
		return tgerr.New(401, "AUTH_KEY_UNREGISTERED")
	}
	if _, ok := in.(*tg.AuthExportLoginTokenRequest); !ok {
		return c.srv.Invoke(ctx, in, out)
	}
	var resp bin.Encoder = &tg.AuthLoginToken{Expires: int(time.Now().Add(30 * time.Second).Unix()), Token: []byte("code")}
	if c.scanned {
		c.signedIn = true
		resp = &tg.AuthLoginTokenSuccess{Authorization: &tg.AuthAuthorization{User: &tg.User{ID: 1}}}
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
	if !c.signedIn {
		return &auth.Status{}, nil
	}
	me := &tg.User{ID: 1, Self: true}
	me.SetAccessHash(77)
	return &auth.Status{Authorized: true, User: me}, nil
}
func (c *scriptedConn) Password(context.Context, string) (*tg.AuthAuthorization, error) {
	return nil, errors.New("the scripted account has no password")
}

type liveRig struct {
	live *gotd.Live
	conn *scriptedConn
	lane *script.Lane
	stop context.CancelFunc
	done chan error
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

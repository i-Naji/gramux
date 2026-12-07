package gotd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/i-Naji/gramux/internal/engine"
)

// authServer answers the login-token requests the way Telegram's schema
// describes them. It stands below gotd's generated client, so the requests
// and replies cross the real encoding.
type authServer struct {
	mu           sync.Mutex
	now          func() time.Time
	exports      int
	accepted     bool // the owner scanned the code
	needPassword bool
	passwordOK   bool
	flood        int
}

func (s *authServer) Invoke(_ context.Context, in bin.Encoder, out bin.Decoder) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := in.(*tg.AuthExportLoginTokenRequest); !ok {
		return fmt.Errorf("authServer does not answer %T", in)
	}
	s.exports++
	var resp bin.Encoder
	switch {
	case s.flood > 0:
		wait := s.flood
		s.flood = 0
		return tgerr.New(420, fmt.Sprintf("FLOOD_WAIT_%d", wait))
	case s.accepted && s.needPassword && !s.passwordOK:
		return tgerr.New(401, "SESSION_PASSWORD_NEEDED")
	case s.accepted:
		resp = &tg.AuthLoginTokenSuccess{Authorization: &tg.AuthAuthorization{User: &tg.User{ID: 7001}}}
	default:
		resp = &tg.AuthLoginToken{Expires: int(s.now().Add(30 * time.Second).Unix()), Token: []byte(fmt.Sprintf("code-%d", s.exports))}
	}
	var b bin.Buffer
	if err := resp.Encode(&b); err != nil {
		return err
	}
	return out.Decode(&b)
}

type loginRig struct {
	srv   *authServer
	login *Login
	now   time.Time
	users []int64
}

func newLogin(t *testing.T) *loginRig {
	t.Helper()
	r := &loginRig{now: time.Date(2026, 12, 9, 20, 30, 0, 0, time.UTC)}
	clock := func() time.Time { return r.now }
	r.srv = &authServer{now: clock}
	r.login = &Login{
		QR:  qrlogin.NewQR(tg.NewClient(r.srv), 1, "hash", qrlogin.Options{}),
		Now: clock,
		CheckPassword: func(_ context.Context, password string) (*tg.AuthAuthorization, error) {
			if password != "correct horse" {
				return nil, tgerr.New(400, "PASSWORD_HASH_INVALID")
			}
			r.srv.mu.Lock()
			r.srv.passwordOK = true
			r.srv.mu.Unlock()
			return &tg.AuthAuthorization{User: &tg.User{ID: 7001}}, nil
		},
		OnAuthorized: func(u *tg.User) { r.users = append(r.users, u.ID) },
	}
	return r
}

func TestStartingALoginGivesACodeToScan(t *testing.T) {
	r := newLogin(t)
	st, err := r.login.Start(ctx)
	if err != nil || st.State != engine.LoginScan || !strings.HasPrefix(st.URL, "tg://login?token=") {
		t.Fatalf("start: %+v %v", st, err)
	}
	if want := r.now.Add(30 * time.Second); !st.Expires.Equal(want) {
		t.Errorf("expires %s, want %s", st.Expires, want)
	}
	again, _ := r.login.Start(ctx)
	if again.URL != st.URL || r.srv.exports != 1 {
		t.Errorf("a second start asked Telegram again: %d exports, url changed=%v", r.srv.exports, again.URL != st.URL)
	}
}

func TestAnExpiredCodeIsReplacedOnTheNextStart(t *testing.T) {
	r := newLogin(t)
	first, _ := r.login.Start(ctx)
	r.now = r.now.Add(31 * time.Second)
	if st := r.login.Status(); st.State != engine.LoginNone || st.Reason != "code_expired" || st.URL != "" {
		t.Errorf("status after expiry: %+v", st)
	}
	second, err := r.login.Start(ctx)
	if err != nil || second.State != engine.LoginScan || second.URL == first.URL {
		t.Errorf("start after expiry: %+v %v", second, err)
	}
}

func TestAScannedCodeConnectsTheAccount(t *testing.T) {
	r := newLogin(t)
	r.login.Start(ctx)
	r.srv.accepted = true
	if err := r.login.Accepted(ctx); err != nil {
		t.Fatal(err)
	}
	if st := r.login.Status(); st.State != engine.LoginDone || st.URL != "" {
		t.Fatalf("after the scan: %+v", st)
	}
	if len(r.users) != 1 || r.users[0] != 7001 {
		t.Errorf("authorized users reported: %v", r.users)
	}
	if st, _ := r.login.Start(ctx); st.State != engine.LoginDone {
		t.Errorf("start on a connected account: %+v", st)
	}
	if len(r.users) != 1 {
		t.Errorf("the account was reported connected %d times", len(r.users))
	}
}

// The update that says "scanned" can be missed. Asking for a code again
// then returns the authorization itself.
func TestAScanWhoseUpdateWasMissedIsFoundOnTheNextStart(t *testing.T) {
	r := newLogin(t)
	r.login.Start(ctx)
	r.srv.accepted = true
	r.now = r.now.Add(31 * time.Second)
	st, err := r.login.Start(ctx)
	if err != nil || st.State != engine.LoginDone || len(r.users) != 1 {
		t.Fatalf("start after a missed update: %+v %v users %v", st, err, r.users)
	}
}

func TestTwoStepVerificationNeedsThePassword(t *testing.T) {
	r := newLogin(t)
	r.srv.needPassword = true
	r.login.Start(ctx)
	r.srv.accepted = true
	if err := r.login.Accepted(ctx); err != nil {
		t.Fatal(err)
	}
	if st := r.login.Status(); st.State != engine.LoginPassword || len(r.users) != 0 {
		t.Fatalf("after the scan: %+v users %v", st, r.users)
	}
	st, err := r.login.Password(ctx, "wrong")
	if err != nil || st.State != engine.LoginPassword || st.Reason != "password_invalid" || len(r.users) != 0 {
		t.Fatalf("wrong password: %+v %v users %v", st, err, r.users)
	}
	st, err = r.login.Password(ctx, "correct horse")
	if err != nil || st.State != engine.LoginDone || len(r.users) != 1 {
		t.Fatalf("right password: %+v %v users %v", st, err, r.users)
	}
}

func TestAPasswordNobodyAskedForIsRefused(t *testing.T) {
	r := newLogin(t)
	if _, err := r.login.Password(ctx, "x"); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("password before any login: %v", err)
	}
	r.login.Start(ctx)
	if _, err := r.login.Password(ctx, "x"); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("password while waiting for a scan: %v", err)
	}
}

func TestAFloodWaitOnTheCodeIsReportedAsOne(t *testing.T) {
	r := newLogin(t)
	r.srv.flood = 17
	_, err := r.login.Start(ctx)
	var flood engine.FloodWait
	if !errors.As(err, &flood) || flood.Wait != 17*time.Second {
		t.Fatalf("err = %v, want a 17 s flood wait", err)
	}
	if st := r.login.Status(); st.State != engine.LoginNone {
		t.Errorf("status after a failed start: %+v", st)
	}
}

var ctx = context.Background()

package gotd

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/engine"
)

const testNumber = "+442079460000"

// phoneServer answers a login by phone number as Telegram's schema describes
// it, below gotd's generated client.
type phoneServer struct {
	kind     tg.AuthSentCodeTypeClass
	sendErr  error // instead of a code
	signErr  error // instead of an answer to a code
	signUp   bool
	password bool
	sent     int
	resent   int
	hash     string
}

func (s *phoneServer) Invoke(_ context.Context, in bin.Encoder, out bin.Decoder) error {
	var resp bin.Encoder
	code := func(kind tg.AuthSentCodeTypeClass) bin.Encoder {
		s.hash = fmt.Sprintf("hash-%d", s.sent+s.resent)
		return &tg.AuthSentCode{Type: kind, PhoneCodeHash: s.hash}
	}
	switch in := in.(type) {
	case *tg.AuthSendCodeRequest:
		if s.sendErr != nil {
			return s.sendErr
		}
		if in.PhoneNumber != testNumber || in.APIID != 1 || in.APIHash != "hash" {
			return tgerr.New(400, "PHONE_NUMBER_INVALID")
		}
		s.sent++
		resp = code(s.kind)
	case *tg.AuthResendCodeRequest:
		if s.sendErr != nil {
			return s.sendErr
		}
		if in.PhoneNumber != testNumber || in.PhoneCodeHash != s.hash {
			return tgerr.New(400, "PHONE_CODE_EXPIRED")
		}
		s.resent++
		resp = code(&tg.AuthSentCodeTypeSMS{Length: 6})
	case *tg.AuthSignInRequest:
		switch {
		case s.signErr != nil:
			return s.signErr
		case in.PhoneNumber != testNumber || in.PhoneCodeHash != s.hash:
			return tgerr.New(400, "PHONE_CODE_EXPIRED")
		case in.PhoneCode != "12345":
			return tgerr.New(400, "PHONE_CODE_INVALID")
		case s.password:
			return tgerr.New(401, "SESSION_PASSWORD_NEEDED")
		case s.signUp:
			resp = &tg.AuthAuthorizationSignUpRequired{}
		default:
			resp = &tg.AuthAuthorization{User: &tg.User{ID: 7001}}
		}
	case *tg.AuthExportLoginTokenRequest:
		resp = &tg.AuthLoginToken{Expires: int(time.Now().Add(time.Hour).Unix()), Token: []byte("code")}
	default:
		return fmt.Errorf("phoneServer does not answer %T", in)
	}
	var b bin.Buffer
	if err := resp.Encode(&b); err != nil {
		return err
	}
	return out.Decode(&b)
}

type phoneRig struct {
	srv   *phoneServer
	login *Login
	now   time.Time
	users []int64
}

func newPhone() *phoneRig {
	r := &phoneRig{srv: &phoneServer{kind: &tg.AuthSentCodeTypeApp{Length: 5}}, now: time.Now()}
	api := tg.NewClient(r.srv)
	r.login = &Login{
		QR: qrlogin.NewQR(api, 1, "hash", qrlogin.Options{}), Auth: auth.NewClient(api, rand.Reader, 1, "hash"),
		Now:          func() time.Time { return r.now },
		OnAuthorized: func(u *tg.User) { r.users = append(r.users, u.ID) },
		CheckPassword: func(_ context.Context, password string) (*tg.AuthAuthorization, error) {
			if password != "correct horse" {
				return nil, auth.ErrPasswordInvalid
			}
			return &tg.AuthAuthorization{User: &tg.User{ID: 7001}}, nil
		},
	}
	return r
}

func TestAPhoneNumberAndItsCodeConnectTheAccount(t *testing.T) {
	r := newPhone()
	st, err := r.login.Phone(ctx, " +44 (20) 7946-0000 ")
	if err != nil || st.State != engine.LoginCode || st.Sent != engine.SentToApp || st.Length != 5 || !st.Expires.After(r.now) {
		t.Fatalf("the number: %+v %v", st, err)
	}
	// The same number again does not cost another code.
	if st, err = r.login.Phone(ctx, "0044 20 7946 0000"); err != nil || st.State != engine.LoginCode || r.srv.sent != 1 {
		t.Fatalf("the number again: %+v %v, %d codes", st, err, r.srv.sent)
	}
	if st, err = r.login.Code(ctx, "99999"); err != nil || st.State != engine.LoginCode || st.Reason != "code_invalid" {
		t.Fatalf("a wrong code: %+v %v", st, err)
	}
	if st, err = r.login.Resend(ctx); err != nil || st.State != engine.LoginCode || st.Sent != engine.SentBySMS || st.Length != 6 || st.Reason != "" {
		t.Fatalf("sent again: %+v %v", st, err)
	}
	// The new code goes with the new hash.
	if st, err = r.login.Code(ctx, " 12345\n"); err != nil || st.State != engine.LoginDone || len(r.users) != 1 || r.users[0] != 7001 {
		t.Fatalf("the code: %+v %v users %v", st, err, r.users)
	}
	if r.login.code != (phoneCode{}) {
		t.Error("the number is kept after the login")
	}
	if st, err = r.login.Phone(ctx, testNumber); err != nil || st.State != engine.LoginDone || r.srv.sent != 1 {
		t.Errorf("a number for an account that is connected: %+v %v", st, err)
	}
}

func TestACodeCanNeedThePasswordToo(t *testing.T) {
	r := newPhone()
	r.srv.password = true
	_, _ = r.login.Phone(ctx, testNumber)
	st, err := r.login.Code(ctx, "12345")
	if err != nil || st.State != engine.LoginPassword || len(r.users) != 0 {
		t.Fatalf("the code: %+v %v", st, err)
	}
	if st, err = r.login.Password(ctx, "wrong"); err != nil || st.Reason != "password_invalid" {
		t.Fatalf("a wrong password: %+v %v", st, err)
	}
	if st, err = r.login.Password(ctx, "correct horse"); err != nil || st.State != engine.LoginDone || len(r.users) != 1 {
		t.Fatalf("the password: %+v %v", st, err)
	}
}

func TestACodeThatRanOutStartsAgain(t *testing.T) {
	for name, over := range map[string]func(r *phoneRig){
		"by Telegram":     func(r *phoneRig) { r.srv.signErr = tgerr.New(400, "PHONE_CODE_EXPIRED") },
		"by the time out": func(r *phoneRig) { r.now = r.now.Add(codeFor) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newPhone()
			_, _ = r.login.Phone(ctx, testNumber)
			over(r)
			st, err := r.login.Code(ctx, "12345")
			if err != nil || st.State != engine.LoginNone || st.Reason != "code_expired" {
				t.Fatalf("%+v %v", st, err)
			}
			r.srv.signErr = nil
			if st, err = r.login.Phone(ctx, testNumber); err != nil || st.State != engine.LoginCode || r.srv.sent != 2 {
				t.Fatalf("once more: %+v %v", st, err)
			}
			if st, err = r.login.Code(ctx, "12345"); err != nil || st.State != engine.LoginDone {
				t.Fatalf("the new code: %+v %v", st, err)
			}
		})
	}
}

// What cannot go on says why and what to do, and never names the number.
func TestAPhoneLoginThatCannotGoOnSaysWhy(t *testing.T) {
	check := func(t *testing.T, st engine.LoginState, err error, want string) {
		t.Helper()
		if !errors.Is(err, engine.ErrRejected) || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
		if err != nil && strings.Contains(err.Error(), "2079460000") {
			t.Errorf("the number is in %q", err)
		}
		if st.State == engine.LoginCode || st.State == engine.LoginDone {
			t.Errorf("state %+v", st)
		}
	}
	for word, want := range map[string]string{
		"PHONE_NUMBER_INVALID": "country code", "PHONE_NUMBER_BANNED": "banned",
		"PHONE_NUMBER_FLOOD": "Wait a day", "API_ID_PUBLISHED_FLOOD": "my.telegram.org",
		"SOMETHING_NEW": "SOMETHING_NEW",
	} {
		t.Run(word, func(t *testing.T) {
			r := newPhone()
			r.srv.sendErr = tgerr.New(400, word)
			st, err := r.login.Phone(ctx, testNumber)
			check(t, st, err, want)
		})
	}
	for _, kind := range []tg.AuthSentCodeTypeClass{
		&tg.AuthSentCodeTypeEmailCode{EmailPattern: "a***@b", Length: 6}, &tg.AuthSentCodeTypeSetUpEmailRequired{},
		&tg.AuthSentCodeTypeFlashCall{Pattern: "*"}, &tg.AuthSentCodeTypeFirebaseSMS{Length: 5},
	} {
		t.Run(kind.TypeName(), func(t *testing.T) {
			r := newPhone()
			r.srv.kind = kind
			st, err := r.login.Phone(ctx, testNumber)
			check(t, st, err, "QR code")
		})
	}
	t.Run("no account", func(t *testing.T) {
		r := newPhone()
		r.srv.signUp = true
		_, _ = r.login.Phone(ctx, testNumber)
		st, err := r.login.Code(ctx, "12345")
		check(t, st, err, "no Telegram account")
	})
	for _, number := range []string{"", "020 7946 0000", "+12", "+44 abc 79460000", "+1234567890123456"} {
		r := newPhone()
		if st, err := r.login.Phone(ctx, number); !errors.Is(err, engine.ErrRejected) || r.srv.sent != 0 {
			t.Errorf("%q: %+v %v", number, st, err)
		}
	}
	r := newPhone()
	if _, err := r.login.Code(ctx, "12345"); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("a code nobody asked for: %v", err)
	}
	if _, err := r.login.Resend(ctx); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("sent again without a number: %v", err)
	}
}

func TestAFailureWhileACodeIsAwaitedKeepsTheCode(t *testing.T) {
	r := newPhone()
	_, _ = r.login.Phone(ctx, testNumber)
	r.srv.sendErr = tgerr.New(406, "SEND_CODE_UNAVAILABLE")
	if st, err := r.login.Resend(ctx); !errors.Is(err, engine.ErrRejected) || st.State != engine.LoginCode {
		t.Errorf("no other way: %+v %v", st, err)
	}
	r.srv.sendErr = tgerr.New(420, "FLOOD_WAIT_60")
	var flood engine.FloodWait
	if st, err := r.login.Resend(ctx); !errors.As(err, &flood) || flood.Wait != time.Minute || st.State != engine.LoginCode {
		t.Errorf("too often: %+v %v", st, err)
	}
	r.srv.signErr = errors.New("connection reset")
	if st, err := r.login.Code(ctx, "12345"); err == nil || st.State != engine.LoginCode {
		t.Errorf("no answer: %+v %v", st, err)
	}
	r.srv.signErr = nil
	if st, err := r.login.Code(ctx, "12345"); err != nil || st.State != engine.LoginDone {
		t.Errorf("then: %+v %v", st, err)
	}
}

func TestTheQRCodeTakesOverFromAPhoneNumber(t *testing.T) {
	r := newPhone()
	_, _ = r.login.Phone(ctx, testNumber)
	if st, err := r.login.Start(ctx); err != nil || st.State != engine.LoginScan {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := r.login.Code(ctx, "12345"); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("the code of a login that was given up: %v", err)
	}
	if st, err := r.login.Phone(ctx, testNumber); err != nil || st.State != engine.LoginCode {
		t.Errorf("and back: %+v %v", st, err)
	}
}

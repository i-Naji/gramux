package gotd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/i-Naji/gramux/internal/engine"
)

// codeFor is how long a code is waited for. Telegram does not say how long
// one works, and ends it itself sooner if it wants to.
const codeFor = 10 * time.Minute

// useQR ends the messages about a login by phone number that cannot go on.
const useQR = "sign in with the QR code instead"

// phoneCode is a login by phone number that waits for its code. It is kept in
// memory only, and never named in an error or a log.
type phoneCode struct {
	number, hash string
}

// phoneNumber is the number in the form Telegram takes: digits with a plus.
func phoneNumber(s string) (string, error) {
	digits := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "", ".", "").Replace(strings.TrimSpace(s))
	digits, plus := strings.CutPrefix(digits, "+")
	if !plus {
		digits, plus = strings.CutPrefix(digits, "00")
	}
	if !plus || len(digits) < 7 || len(digits) > 15 || strings.Trim(digits, "0123456789") != "" {
		return "", fmt.Errorf("%w: give the phone number with its country code, such as +44 20 7946 0000", engine.ErrRejected)
	}
	return "+" + digits, nil
}

// Phone asks Telegram to send a login code for a phone number. A code that is
// still awaited for the same number is not asked for again: Telegram allows
// few of them, and Resend is there for one that did not arrive.
func (l *Login) Phone(ctx context.Context, phone string) (engine.LoginState, error) {
	number, err := phoneNumber(phone)
	if err != nil {
		return engine.LoginState{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch st := l.status(); {
	case st.State == engine.LoginDone:
		return st, nil
	case st.State == engine.LoginCode && l.code.number == number:
		return st, nil
	}
	sent, err := l.Auth.SendCode(ctx, number, auth.SendCodeOptions{})
	return l.codeSent(ctx, number, sent, err)
}

// Resend asks Telegram to send the code again, in the next way it has.
func (l *Login) Resend(ctx context.Context) (engine.LoginState, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if st := l.status(); st.State != engine.LoginCode {
		return st, fmt.Errorf("%w: no code is expected; start again with the phone number", engine.ErrRejected)
	}
	sent, err := l.Auth.ResendCode(ctx, l.code.number, l.code.hash)
	if tgerr.Is(err, "SEND_CODE_UNAVAILABLE") {
		return l.status(), fmt.Errorf("%w: Telegram has no other way to send this code; look for it in your Telegram app, or %s", engine.ErrRejected, useQR)
	}
	return l.codeSent(ctx, l.code.number, sent, err)
}

// codeSent turns the answer to a request for a code into a state. Callers
// hold l.mu.
func (l *Login) codeSent(ctx context.Context, number string, sent tg.AuthSentCodeClass, err error) (engine.LoginState, error) {
	if err != nil {
		if tgerr.Is(err, "PHONE_CODE_EXPIRED") {
			return l.codeOver("code_expired"), nil
		}
		return l.status(), phoneErr(err)
	}
	switch s := sent.(type) {
	case *tg.AuthSentCode:
		way, length, ok := delivery(s.Type)
		if !ok {
			l.codeOver("")
			return l.status(), fmt.Errorf("%w: Telegram wants to send this code in a way that Gramux cannot take (%s); %s", engine.ErrRejected, way, useQR)
		}
		l.code = phoneCode{number: number, hash: s.PhoneCodeHash}
		l.st = engine.LoginState{State: engine.LoginCode, Sent: way, Length: length, Expires: l.Now().Add(codeFor).UTC()}
		return l.st, nil
	case *tg.AuthSentCodeSuccess:
		if a, ok := s.Authorization.(*tg.AuthAuthorization); ok {
			return l.fromImport(ctx, a, nil)
		}
	}
	l.codeOver("")
	return l.status(), fmt.Errorf("%w: Telegram does not send a login code for this number; %s", engine.ErrRejected, useQR)
}

// Code answers the code that Telegram sent. It is passed on and not kept.
func (l *Login) Code(ctx context.Context, code string) (engine.LoginState, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if st := l.status(); st.State != engine.LoginCode {
		if st.Reason == "code_expired" {
			return st, nil
		}
		return st, fmt.Errorf("%w: no code is expected; start again with the phone number", engine.ErrRejected)
	}
	a, err := l.Auth.SignIn(ctx, l.code.number, strings.TrimSpace(code), l.code.hash)
	var signUp *auth.SignUpRequired
	switch {
	case err == nil:
		l.code = phoneCode{}
		return l.fromImport(ctx, a, nil)
	case errors.Is(err, auth.ErrPasswordAuthNeeded):
		l.code = phoneCode{}
		l.st = engine.LoginState{State: engine.LoginPassword}
		return l.st, nil
	case errors.As(err, &signUp):
		l.codeOver("")
		return l.status(), fmt.Errorf("%w: this number has no Telegram account. Make one in a Telegram app first", engine.ErrRejected)
	case tgerr.Is(err, "PHONE_CODE_INVALID", "PHONE_CODE_EMPTY"):
		l.st.Reason = "code_invalid"
		return l.st, nil
	case tgerr.Is(err, "PHONE_CODE_EXPIRED"):
		return l.codeOver("code_expired"), nil
	}
	return l.status(), phoneErr(err)
}

// codeOver forgets the code that was awaited. Callers hold l.mu.
func (l *Login) codeOver(reason string) engine.LoginState {
	l.code, l.st = phoneCode{}, engine.LoginState{State: engine.LoginNone, Reason: reason}
	return l.st
}

// delivery says how a code was sent, and how long it is if that is known.
func delivery(t tg.AuthSentCodeTypeClass) (way string, length int, ok bool) {
	switch t := t.(type) {
	case *tg.AuthSentCodeTypeApp:
		return engine.SentToApp, t.Length, true
	case *tg.AuthSentCodeTypeSMS:
		return engine.SentBySMS, t.Length, true
	case *tg.AuthSentCodeTypeCall:
		return engine.SentByCall, t.Length, true
	case *tg.AuthSentCodeTypeFragmentSMS:
		return engine.SentToFragment, t.Length, true
	case *tg.AuthSentCodeTypeSMSWord:
		return engine.SentAsWord, 0, true
	case *tg.AuthSentCodeTypeSMSPhrase:
		return engine.SentAsPhrase, 0, true
	case *tg.AuthSentCodeTypeEmailCode:
		return "by email", 0, false
	case *tg.AuthSentCodeTypeSetUpEmailRequired:
		return "it asks for an email address first", 0, false
	}
	return "only its own apps can read it", 0, false
}

// phoneErr says what Telegram has against a number, without the number.
func phoneErr(err error) error {
	for word, says := range map[string]string{
		"PHONE_NUMBER_INVALID":     "Telegram does not know this phone number. Check it and its country code",
		"PHONE_NUMBER_BANNED":      "Telegram banned this phone number. Open Telegram's own app to see how to appeal",
		"PHONE_NUMBER_FLOOD":       "too many codes were asked for this number. Wait a day, or " + useQR,
		"PHONE_PASSWORD_FLOOD":     "too many wrong tries for this number. Wait a day, or " + useQR,
		"PHONE_NUMBER_UNOCCUPIED":  "this number has no Telegram account. Make one in a Telegram app first",
		"API_ID_PUBLISHED_FLOOD":   "Telegram does not accept this API ID, because it is a public one. Make your own at https://my.telegram.org",
		"PHONE_PASSWORD_PROTECTED": "Telegram does not send a code for this number; " + useQR,
	} {
		if tgerr.Is(err, word) {
			return fmt.Errorf("%w: %s", engine.ErrRejected, says)
		}
	}
	return classify(err)
}

// phoneLogin is the login of a user account that has a connection.
func (l *Live) phoneLogin(ctx context.Context, a engine.Account, do func(*Login) (engine.LoginState, error)) (engine.LoginState, error) {
	if l.isBot(a) {
		return engine.LoginState{}, fmt.Errorf("%w: a bot has no phone number", engine.ErrRejected)
	}
	if src, ok := l.Sources[a]; ok {
		return engine.LoginState{}, fmt.Errorf("%w: %s uses %s in place; it is not signed in here", engine.ErrRejected, a, src.Describe())
	}
	login, err := l.wakeUp(ctx, a)
	if err != nil || login == nil {
		return connecting, err
	}
	st, err := do(login)
	if err != nil {
		_ = l.account(a, true).refusal() // told now
	}
	return st, err
}

// SubmitPhone implements engine.PhoneLogin.
func (l *Live) SubmitPhone(ctx context.Context, a engine.Account, phone string) (engine.LoginState, error) {
	return l.phoneLogin(ctx, a, func(in *Login) (engine.LoginState, error) { return in.Phone(ctx, phone) })
}

// ResendCode implements engine.PhoneLogin.
func (l *Live) ResendCode(ctx context.Context, a engine.Account) (engine.LoginState, error) {
	return l.phoneLogin(ctx, a, func(in *Login) (engine.LoginState, error) { return in.Resend(ctx) })
}

// SubmitCode implements engine.PhoneLogin.
func (l *Live) SubmitCode(ctx context.Context, a engine.Account, code string) (engine.LoginState, error) {
	return l.phoneLogin(ctx, a, func(in *Login) (engine.LoginState, error) { return in.Code(ctx, code) })
}

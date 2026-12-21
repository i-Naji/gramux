package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
)

// authFlags choose how a new account is authorized.
type authFlags struct {
	qr, phone         bool
	tdata, sessionStr string
	passcode          string
	tdataAccount      int
	mode              string
	botToken          string
	allowUsers        string
}

func (f *authFlags) register(fs *flag.FlagSet) {
	fs.BoolVar(&f.qr, "qr", false, "managed login: scan a QR code with gramux login after serve starts")
	fs.BoolVar(&f.phone, "phone", false, "managed login with your phone number and a code that Telegram sends")
	fs.StringVar(&f.tdata, "tdata", "", "Telegram Desktop's tdata folder, used in place")
	fs.IntVar(&f.tdataAccount, "tdata-account", 0, "which account of the tdata folder, from 0")
	fs.StringVar(&f.passcode, "passcode-file", "", "file holding Telegram Desktop's local passcode, if it has one")
	fs.StringVar(&f.sessionStr, "session-file", "", "file holding a Telethon, Pyrogram, GramJS or gogram session string, used in place")
	fs.StringVar(&f.mode, "mode", "", "light or normal; default light for --tdata and --session-file, normal for --qr")
	fs.StringVar(&f.botToken, "bot-token-file", "", "a bot account: file that only you can read, with its token from @BotFather")
	fs.StringVar(&f.allowUsers, "allow-users", "", "bot accounts: people besides the paired owner who may drive it, as user:123")
}

func (f authFlags) given() bool {
	return f.managed() || f.tdata != "" || f.sessionStr != "" || f.botToken != ""
}

// managed reports whether Gramux makes the login itself.
func (f authFlags) managed() bool { return f.qr || f.phone }

// account builds the entry. Files are checked to exist; their content is
// not read until the service connects.
func (f authFlags) account(tenant, id string) (config.Account, error) {
	a := config.Account{Tenant: tenant, ID: id, Mode: f.mode}
	if err := configfile.CheckName("tenant", tenant); err != nil {
		return a, err
	}
	if err := configfile.CheckName("account", id); err != nil {
		return a, err
	}
	n := 0
	for _, b := range []bool{f.qr, f.phone, f.tdata != "", f.sessionStr != "", f.botToken != ""} {
		if b {
			n++
		}
	}
	if n != 1 {
		return a, errors.New("choose one way to authorize the account: --qr, --phone, --tdata DIR, --session-file FILE or --bot-token-file FILE")
	}
	if f.allowUsers != "" && f.botToken == "" {
		return a, errors.New("--allow-users goes with --bot-token-file")
	}
	if f.botToken != "" {
		if f.mode == "light" {
			return a, errors.New("a bot stays connected to receive messages: leave out --mode light")
		}
		file, err := absPath(f.botToken)
		if err != nil {
			return a, err
		}
		if err := refuseOpen("--bot-token-file", file); err != nil {
			return a, err
		}
		a.Kind, a.BotToken, a.Mode = config.KindBot, file, ""
		for _, u := range access.SplitList(f.allowUsers) {
			if !strings.HasPrefix(u, "user:") {
				return a, fmt.Errorf("--allow-users %q: name each person by id, such as user:123", u)
			}
			a.AllowUsers = append(a.AllowUsers, u)
		}
		return a, nil
	}
	if f.mode != "" && f.mode != "light" && f.mode != "normal" {
		return a, fmt.Errorf("--mode %q: light or normal", f.mode)
	}
	if f.managed() && f.mode == "light" {
		return a, errors.New("a login of its own is made in normal mode: leave out --mode light. Once it is signed in, \"mode\": \"light\" can be set in the configuration")
	}
	if f.tdata == "" && (f.passcode != "" || f.tdataAccount != 0) {
		return a, errors.New("--passcode-file and --tdata-account go with --tdata")
	}
	if f.tdataAccount < 0 {
		return a, errors.New("--tdata-account counts from 0")
	}
	switch {
	case f.tdata != "":
		dir, err := absPath(f.tdata)
		if err != nil {
			return a, err
		}
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return a, fmt.Errorf("--tdata %s is not a folder", dir)
		}
		pass, err := absPath(f.passcode)
		if err != nil {
			return a, err
		}
		if pass != "" {
			if err := refuseOpen("--passcode-file", pass); err != nil {
				return a, err
			}
		}
		a.Session = &config.SessionSource{TData: dir, TDataAccount: f.tdataAccount, PasscodeFile: pass}
	case f.sessionStr != "":
		file, err := absPath(f.sessionStr)
		if err != nil {
			return a, err
		}
		if err := refuseOpen("--session-file", file); err != nil {
			return a, err
		}
		if isSQLite(file) {
			return a, fmt.Errorf("%s is a .session file that Telethon or Pyrogram writes to while it runs, so it is not used in place. Add the account with --qr, then copy the login in while Gramux is stopped: gramux import --account %s --session-file %s", file, id, configfile.Quote(file))
		}
		a.Session = &config.SessionSource{StringFile: file}
	}
	return a, nil
}

// describeAccount says how an account is authorized, without its secrets.
func describeAccount(a config.Account, engine string) string {
	switch {
	case engine == config.EngineFixture:
		return "fixture"
	case a.IsBot():
		who := "its paired owner"
		if len(a.AllowUsers) > 0 {
			who += " and " + strings.Join(a.AllowUsers, ", ")
		}
		return "bot, token file " + a.BotToken + "; driven by " + who + " (pair with gramux login)"
	case a.Session != nil && a.Session.TData != "":
		return fmt.Sprintf("Telegram Desktop data at %s (account %d), in place", a.Session.TData, a.Session.TDataAccount)
	case a.Session != nil:
		return "session string file " + a.Session.StringFile + ", in place"
	}
	return "managed login (gramux login)"
}

// expiresAt reads --expires: a span from now, such as 24h or 7d, or a time.
func expiresAt(v string, now time.Time) (time.Time, error) {
	if days, ok := strings.CutSuffix(v, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n > 0 && n <= 3650 {
			return now.Add(time.Duration(n) * 24 * time.Hour).UTC().Truncate(time.Second), nil
		}
	}
	if d, err := time.ParseDuration(v); err == nil && d > 0 {
		return now.Add(d).UTC().Truncate(time.Second), nil
	}
	if at, err := time.Parse(time.RFC3339, v); err == nil && at.After(now) {
		return at.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("--expires %q: give a span such as 24h or 7d, or a future time such as 2027-01-31T18:00:00Z", v)
}

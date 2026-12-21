package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/engine"
	"golang.org/x/term"
	"rsc.io/qr"
)

// loginOptions is what the login command needs to reach a running service.
type loginOptions struct {
	URL       string // base URL of the service
	Account   string
	ConfigArg string // for the next command printed after pairing
	StartHow  string // how to start a service that does not answer
	Token     string // a token with the accounts scope
	Poll      time.Duration
	Out       io.Writer
	// Password asks the owner for the two-step verification password.
	Password func() (string, error)
	// Repair forgets a bot's paired owner first, to pair someone else.
	Repair bool
}

// drawQR writes text as a QR code in half-height blocks, light on dark with a
// light border, which is what phone cameras expect on any terminal theme.
func drawQR(w io.Writer, text string) error {
	code, err := qr.Encode(text, qr.L)
	if err != nil {
		return err
	}
	const border = 2
	dark := func(x, y int) bool {
		x, y = x-border, y-border
		return x >= 0 && y >= 0 && x < code.Size && y < code.Size && code.Black(x, y)
	}
	var b strings.Builder
	for y := 0; y < code.Size+2*border; y += 2 {
		b.WriteString("\x1b[40;97m")
		for x := 0; x < code.Size+2*border; x++ {
			switch top, bottom := dark(x, y), dark(x, y+1); {
			case !top && !bottom:
				b.WriteString("█")
			case !top:
				b.WriteString("▀")
			case !bottom:
				b.WriteString("▄")
			default:
				b.WriteString(" ")
			}
		}
		b.WriteString("\x1b[0m\n")
	}
	_, err = io.WriteString(w, b.String())
	return err
}

func (o loginOptions) call(ctx context.Context, method, path string, body any) (engine.LoginState, error) {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return engine.LoginState{}, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(o.URL, "/")+"/admin/accounts/"+o.Account+path, rd)
	if err != nil {
		return engine.LoginState{}, err
	}
	req.Header.Set("Authorization", "Bearer "+o.Token)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return engine.LoginState{}, err
		}
		return engine.LoginState{}, errors.New(diag.Unreachable(o.URL, err) + "; start Gramux first: " + or(o.StartHow, "gramux serve"+o.ConfigArg+" in another terminal"))
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return engine.LoginState{}, err
	}
	if res.StatusCode != http.StatusOK {
		var failed struct {
			Error struct{ Code, Message, Action string } `json:"error"`
		}
		_ = json.Unmarshal(raw, &failed)
		err := fmt.Errorf("the service answered %d %s: %s", res.StatusCode, failed.Error.Code, failed.Error.Message)
		if failed.Error.Action != "" {
			err = fmt.Errorf("%w; %s", err, failed.Error.Action)
		}
		return engine.LoginState{}, err
	}
	var st engine.LoginState
	return st, json.Unmarshal(raw, &st)
}

// login walks the owner through connecting an account: it shows the code,
// replaces it when it expires, asks for the two-step password if the account
// has one, and returns when the account is connected.
func login(ctx context.Context, o loginOptions) error {
	p := func(format string, args ...any) { fmt.Fprintf(o.Out, format+"\n", args...) }
	pause := func() error {
		select {
		case <-ctx.Done():
			return fmt.Errorf("gave up waiting: %w", ctx.Err())
		case <-time.After(o.Poll):
			return nil
		}
	}
	shown, waiting := "", false
	path := "/login"
	if o.Repair {
		path = "/login/repair"
	}
	for {
		st, err := o.call(ctx, http.MethodPost, path, nil)
		path = "/login" // repair once, then follow the pairing
		if err != nil {
			return err
		}
		switch st.State {
		case engine.LoginDone:
			if strings.HasPrefix(st.Reason, "paired with ") {
				p("%s is %s. To pair someone else, run gramux login %s --repair%s", o.Account, st.Reason, o.Account, o.ConfigArg)
				return nil
			}
			p("%s is connected.", o.Account)
			return nil
		case engine.LoginPassword:
			if st.Reason == "password_invalid" {
				p("That is not the right password.")
			}
			p("This account has two-step verification.")
			password, err := o.Password()
			if err != nil {
				return err
			}
			st, err = o.call(ctx, http.MethodPost, "/login/password", map[string]string{"password": password})
			if err != nil {
				return err
			}
			if st.State == engine.LoginPassword {
				p("That is not the right password.")
			}
			continue
		case engine.LoginScan:
			if st.URL != shown {
				shown = st.URL
				p("")
				if err := drawQR(o.Out, st.URL); err != nil {
					return err
				}
				if st.Reason == "pair" {
					p("Pair the bot with your own Telegram account: scan this with your phone's camera, or open")
					p("  %s", st.URL)
					p("and press Start. Only the person who opens it becomes the bot's owner; the link works once.")
				} else {
					p("On your phone: Telegram, Settings, Devices, Link Desktop Device, then scan this code.")
				}
				p("The code is replaced when it expires.")
			}
			// Watch without asking Telegram until the code is used or runs out.
			for st.State == engine.LoginScan && time.Now().Before(st.Expires) {
				if err := pause(); err != nil {
					return err
				}
				if st, err = o.call(ctx, http.MethodGet, "/login", nil); err != nil {
					return err
				}
			}
			if st.State == engine.LoginScan {
				// Past its time by this clock; let the service decide.
				if err := pause(); err != nil {
					return err
				}
			}
		default:
			if !waiting {
				waiting = true
				p("Waiting for the service to reach Telegram (%s)...", strings.ReplaceAll(st.Reason, "_", " "))
			}
			if err := pause(); err != nil {
				return err
			}
		}
	}
}

// askPassword reads a password from the terminal without showing it.
func askPassword(out io.Writer) func() (string, error) {
	return func() (string, error) {
		fd := int(os.Stdin.Fd())
		if !term.IsTerminal(fd) {
			return "", errors.New("the two-step password must be typed at a terminal")
		}
		fmt.Fprint(out, "Password: ")
		raw, err := term.ReadPassword(fd)
		fmt.Fprintln(out)
		return string(raw), err
	}
}

// safeURL refuses an address to which the owner's token and passwords would go
// unencrypted over a network.
func safeURL(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("--url %q is not an address such as http://127.0.0.1:8787", address)
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme == "https" || u.Hostname() == "localhost" || ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("--url %s: your token and password would cross the network unencrypted. Use https, or run login on the computer that runs Gramux", address)
}

// ownerFlags reach the running service as its owner, for one account.
type ownerFlags struct {
	path, address, account, tokenFile *string
}

func ownerFlagsOf(fs *flag.FlagSet) ownerFlags {
	return ownerFlags{
		path:      fs.String("config", "", "configuration file; supplies the address and the owner token file"),
		address:   fs.String("url", "", "address of the running service (default from the configuration, else http://127.0.0.1:8787)"),
		account:   fs.String("account", "", "account id, as in the configuration (default: its only one)"),
		tokenFile: fs.String("token-file", "", "file holding a token with the accounts scope"),
	}
}

// options finds the service, the account and the owner's token. words are the
// arguments that are no flags: the account, if it is given.
func (f ownerFlags) options(c *cli, what string, words []string) (loginOptions, error) {
	o := loginOptions{URL: *f.address, Account: *f.account, Poll: 2 * time.Second, Out: c.out, Password: askPassword(c.out)}
	if len(words) > 1 || len(words) == 1 && o.Account != "" {
		return o, fmt.Errorf("name one account: gramux %s ACCOUNT", what)
	}
	if len(words) == 1 {
		o.Account = words[0]
	}
	var err error
	if o.Token, err = c.tokenFrom(*f.tokenFile); err != nil {
		return o, err
	}
	if o.URL != "" {
		if err := safeURL(o.URL); err != nil {
			return o, err
		}
	}
	// The configuration supplies what was not given.
	var cfg *config.Config
	file, err := c.configPath(*f.path)
	if err == nil {
		if cfg, err = config.Load(file); err != nil {
			cfg = nil
			if *f.path != "" {
				return o, err
			}
		}
	}
	if o.Account, err = loginAccount(o.Account, what, cfg); err != nil {
		return o, err
	}
	if cfg != nil {
		o.ConfigArg, o.StartHow = diag.ConfigArg(file, c.getenv), c.startHow(file)
		own := diag.BaseURL(cfg.Listen)
		if o.URL == "" {
			o.URL = own
		}
		// The token of this configuration goes to its own service only.
		if o.Token == "" && strings.TrimRight(o.URL, "/") == own {
			// The token says whose account it is, so a guess could reach the
			// account of another tenant.
			var of []engine.Account
			for _, a := range cfg.AccountList {
				if a.ID == o.Account {
					of = append(of, engine.Account{Tenant: a.Tenant, User: a.ID})
				}
			}
			if len(of) > 1 {
				return o, fmt.Errorf("account %s is in several tenants; give the token of the owner of the one you mean with --token-file", o.Account)
			}
			if len(of) == 1 {
				o.Token = ownerToken(file, cfg, of[0])
			}
		}
	}
	if o.URL == "" {
		o.URL = "http://127.0.0.1:8787"
	}
	if o.Token == "" {
		return o, fmt.Errorf("%s needs an owner token: --token-file FILE, GRAMUX_TOKEN, or an owner token file from gramux setup, which is used only for the address in the configuration", what)
	}
	return o, nil
}

func (c *cli) loginCmd(ctx context.Context, args []string) error {
	fs := c.flags("login", c.out)
	own := ownerFlagsOf(fs)
	repair := fs.Bool("repair", false, "bot accounts: forget the paired owner and pair again")
	words, done, err := parseMixed(fs, args)
	if done {
		return err
	}
	o, err := own.options(c, "login", words)
	if err != nil {
		return err
	}
	o.Repair = *repair
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	return login(ctx, o)
}

// logoutCmd ends an account's login at Telegram. The account stays.
func (c *cli) logoutCmd(ctx context.Context, args []string) error {
	fs := c.flags("logout", c.out)
	own := ownerFlagsOf(fs)
	words, done, err := parseMixed(fs, args)
	if done {
		return err
	}
	o, err := own.options(c, "logout", words)
	if err != nil {
		return err
	}
	if err := logout(ctx, o); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "%s is signed out of Telegram. Its access and data here stay. To sign in again: gramux login %s%s\n", o.Account, o.Account, o.ConfigArg)
	return nil
}

func logout(ctx context.Context, o loginOptions) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, err := o.call(ctx, http.MethodPost, "/logout", nil)
	return err
}

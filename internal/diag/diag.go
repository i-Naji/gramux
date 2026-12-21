// Package diag reports on an instance: what is configured, whether the
// service answers, and whether an agent's credential reaches MCP. Every
// check is bounded and reads nothing from Telegram: no messages, no login
// attempts, no writes.
package diag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/private"
	"github.com/i-Naji/gramux/internal/version"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Status is the outcome of a check.
type Status string

const (
	OK           Status = "ok"
	Warn         Status = "warn"
	Fail         Status = "fail"
	Unavailable  Status = "unavailable"
	Unauthorized Status = "unauthorized"
	Skipped      Status = "skipped"
)

// Check is one line of a report.
type Check struct {
	Name     string
	Status   Status
	Detail   string
	Next     string // what to do about it
	Required bool   // a failure makes the report fail
}

// Failed reports whether any required check did not pass.
func Failed(checks []Check) bool {
	for _, c := range checks {
		if c.Required && c.Status != OK && c.Status != Warn {
			return true
		}
	}
	return false
}

// Write prints checks, one per line, with their next steps.
func Write(w io.Writer, checks []Check) {
	for _, c := range checks {
		fmt.Fprintf(w, "%-13s %-22s %s\n", "["+string(c.Status)+"]", c.Name, c.Detail)
		if c.Next != "" && c.Status != OK {
			fmt.Fprintf(w, "%-13s %-22s → %s\n", "", "", c.Next)
		}
	}
}

// BaseURL is the address local clients use for a listen address: a
// wildcard host is reached on loopback.
func BaseURL(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://" + listen
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
		if ip != nil && ip.To4() == nil {
			host = "::1"
		}
	}
	return "http://" + net.JoinHostPort(host, port)
}

// client never follows redirects, so a bearer token never goes anywhere
// but where it was sent.
func client(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		// One connection per call, closed after it: a check leaves nothing
		// open on the service.
		Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
	}
}

// Options choose what doctor checks.
type Options struct {
	ConfigPath string
	Access     string // the caller to check; empty picks the only agent caller
	TokenFile  string // overrides the caller's file in the tokens directory
	Tools      string // as a registration would ask; empty uses the caller's default
	Account    string // as a registration would bind; empty uses the caller's default
	// LoginState also asks the service for each account's login state.
	// On the live engine that may connect an idle account.
	LoginState bool
	Timeout    time.Duration // per call; default 5s
	// Getenv finds the default configuration path, so hints leave out
	// --config for it; nil uses the process environment.
	Getenv func(string) string
	// Start and Restart are the commands that start and restart the service
	// here; empty means gramux serve in a terminal.
	Start, Restart string
}

func (o Options) start() string {
	if o.Start != "" {
		return o.Start
	}
	return "gramux serve" + ConfigArg(o.ConfigPath, o.Getenv) + " in another terminal"
}

func (o Options) restart() string {
	if o.Restart != "" {
		return o.Restart
	}
	return "restart gramux serve"
}

// ConfigArg is " --config PATH" for hints, or "" when path is the default.
func ConfigArg(path string, getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if def, err := configfile.DefaultPath(getenv); err == nil && def == path {
		return ""
	}
	return " --config " + configfile.Quote(path)
}

// Reach is what a probe of the service found.
type Reach struct {
	Status Status
	Detail string
}

// Probe asks base/path once.
func Probe(ctx context.Context, base, path string, timeout time.Duration) Reach {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return Reach{Fail, err.Error()}
	}
	res, err := client(timeout).Do(req)
	if err != nil {
		return Reach{Unavailable, Unreachable(base, err)}
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	var v struct{ Status string }
	_ = json.Unmarshal(body, &v)
	if res.StatusCode != http.StatusOK {
		return Reach{Fail, fmt.Sprintf("%s answered %d %s", path, res.StatusCode, v.Status)}
	}
	return Reach{OK, v.Status}
}

// Refused reports whether err is a refused connection: nothing listens there.
func Refused(err error) bool { return errors.Is(err, refused) }

// Unreachable says in words why the service at base did not answer.
func Unreachable(base string, err error) string {
	switch {
	case errors.Is(err, refused):
		return "nothing is listening at " + base
	case errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err):
		return "no answer from " + base + " in time"
	}
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	return fmt.Sprintf("cannot reach %s: %v", base, err)
}

// pick returns the caller to check: the named one, or the only agent.
func pick(cfg []config.Token, name string) (config.Token, error) {
	if name != "" {
		for _, t := range cfg {
			if t.Name == name {
				return t, nil
			}
		}
		return config.Token{}, fmt.Errorf("there is no access called %q", name)
	}
	var agents []config.Token
	for _, t := range cfg {
		if !access.IsOwner(t) {
			agents = append(agents, t)
		}
	}
	switch len(agents) {
	case 0:
		return config.Token{}, errors.New("no agent access is configured")
	case 1:
		return agents[0], nil
	}
	var names []string
	for _, t := range agents {
		names = append(names, t.Name)
	}
	return config.Token{}, fmt.Errorf("several agents have access (%s); choose one with --access", strings.Join(names, ", "))
}

// OwnerToken finds an owner caller that suits wants and whose token file is
// in the tokens directory, and reads the token.
func OwnerToken(path string, tokens []config.Token, wants func(config.Token) bool) (config.Token, string) {
	for _, t := range tokens {
		if access.IsOwner(t) && wants(t) {
			if st, file, _ := configfile.CheckToken(path, t.Name, t.SHA256); st == configfile.TokenMatches {
				tok, err := configfile.ReadToken(file)
				if err == nil {
					return t, tok
				}
			}
		}
	}
	return config.Token{}, ""
}

// Doctor runs every check in order and returns them.
func Doctor(ctx context.Context, o Options) []Check {
	if o.Timeout <= 0 {
		o.Timeout = 5 * time.Second
	}
	var out []Check
	add := func(c Check) Check { out = append(out, c); return c }
	cfgFlag := ConfigArg(o.ConfigPath, o.Getenv)

	cfg, err := config.Load(o.ConfigPath)
	if err != nil {
		next, detail := "fix the file and run gramux doctor again", err.Error()
		if errors.Is(err, fs.ErrNotExist) {
			next, detail = "gramux setup"+cfgFlag, "none yet at "+o.ConfigPath
		}
		add(Check{Name: "configuration", Status: Fail, Detail: detail, Next: next, Required: true})
		return out
	}
	add(Check{Name: "configuration", Status: OK, Required: true,
		Detail: fmt.Sprintf("%s: engine %s, %d account(s), %d caller(s)", o.ConfigPath, cfg.Engine, len(cfg.AccountList), len(cfg.Tokens))})

	t, err := pick(cfg.Tokens, o.Access)
	var token string
	if err != nil {
		add(Check{Name: "agent access", Status: Fail, Detail: err.Error(), Next: "run gramux access list" + cfgFlag, Required: true})
	} else {
		file := o.TokenFile
		if file == "" {
			file, _ = configfile.TokenPath(o.ConfigPath, t.Name)
		}
		token, err = configfile.ReadToken(file)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			add(Check{Name: "agent credential", Status: Fail, Detail: "no token file at " + file,
				Next: "pass --token-file, or make a new one: gramux access add " + t.Name + " --rotate …", Required: true})
		case err != nil:
			add(Check{Name: "agent credential", Status: Fail, Detail: err.Error(), Required: true})
		case config.Hash(token) != t.SHA256:
			token = ""
			add(Check{Name: "agent credential", Status: Fail, Detail: file + " does not hold the token of access " + t.Name,
				Next: "use the file made with this access, or rotate it: gramux access add " + t.Name + " --rotate …", Required: true})
		default:
			add(Check{Name: "agent credential", Status: OK, Required: true, Detail: fmt.Sprintf("%s (%s)", t.Name, access.Describe(t))})
		}
		if access.IsOwner(t) {
			add(Check{Name: "agent credential", Status: Warn, Detail: t.Name + " can connect accounts; give agents their own access instead"})
		}
	}

	out = append(out, sharedFiles(cfg)...)
	base := BaseURL(cfg.Listen)
	health := Probe(ctx, base, "/healthz", o.Timeout)
	serveNext := o.start() + "; then run doctor again"
	if health.Status != OK {
		add(Check{Name: "service", Status: health.Status, Detail: health.Detail, Next: serveNext, Required: true})
		add(Check{Name: "storage", Status: Skipped, Detail: "the service is not answering"})
		add(Check{Name: "accounts", Status: Skipped, Detail: "the service is not answering"})
		add(Check{Name: "mcp", Status: Skipped, Detail: "the service is not answering", Required: true})
		return out
	}
	add(Check{Name: "service", Status: OK, Detail: base + " answers", Required: true})
	ready := Probe(ctx, base, "/readyz", o.Timeout)
	add(Check{Name: "storage", Status: ready.Status, Detail: ready.Detail, Required: true,
		Next: "check that the database " + cfg.Database + " is on a working disk, then restart serve"})

	out = append(out, accountChecks(ctx, o, cfg, base, t)...)

	if token == "" {
		add(Check{Name: "mcp", Status: Skipped, Detail: "no usable agent credential", Required: true})
		return out
	}
	tools, account := o.Tools, o.Account
	if tools == "" {
		tools = access.Tools(t.Scopes)
	}
	if account == "" {
		account = access.Account(t)
	}
	out = append(out, mcpCheck(ctx, o, base, token, tools, account, t))
	return out
}

// sharedFiles warns of files that open an account and that others can read.
// Gramux takes no such file any more, but goes on with one that it has.
func sharedFiles(cfg *config.Config) []Check {
	var out []Check
	for _, a := range cfg.AccountList {
		if a.Session == nil {
			continue
		}
		for _, file := range []string{a.Session.StringFile, a.Session.PasscodeFile} {
			if file != "" && errors.Is(private.Check(file), private.ErrShared) {
				out = append(out, Check{Name: "session file " + a.ID, Status: Warn, Detail: file + " can be read by others, and it opens the account", Next: private.Advice(file)})
			}
		}
	}
	return out
}

func accountChecks(ctx context.Context, o Options, cfg *config.Config, base string, agent config.Token) []Check {
	var out []Check
	tenant := agent.Tenant
	if tenant == "" && len(cfg.AccountList) > 0 {
		tenant = cfg.AccountList[0].Tenant
	}
	own, token := OwnerToken(o.ConfigPath, cfg.Tokens, func(t config.Token) bool { return t.Tenant == tenant })
	if token == "" {
		return append(out, Check{Name: "accounts", Status: Skipped, Detail: "no owner token file for tenant " + tenant + "; account state is not checked"})
	}
	var listed struct {
		Accounts []string `json:"accounts"`
	}
	code, err := getJSON(ctx, base+"/admin/accounts", token, o.Timeout, &listed)
	switch {
	case err != nil:
		return append(out, Check{Name: "accounts", Status: Unavailable, Detail: err.Error()})
	case code == http.StatusUnauthorized:
		return append(out, Check{Name: "accounts", Status: Unauthorized, Detail: "the service does not know the owner token " + own.Name,
			Next: o.restart() + ", so that it reads the current configuration"})
	case code != http.StatusOK:
		return append(out, Check{Name: "accounts", Status: Fail, Detail: fmt.Sprintf("/admin/accounts answered %d", code)})
	}
	out = append(out, Check{Name: "accounts", Status: OK, Detail: "owner " + own.Name + " sees " + strings.Join(listed.Accounts, ", ")})
	var stats struct {
		Open int `json:"open_actions"`
	}
	if code, err := getJSON(ctx, base+"/admin/stats", token, o.Timeout, &stats); err == nil && code == http.StatusOK && stats.Open > 0 {
		out = append(out, Check{Name: "open actions", Status: Warn, Detail: fmt.Sprintf("%d writes have an unknown outcome or were sent in part", stats.Open),
			Next: "gramux action list" + ConfigArg(o.ConfigPath, o.Getenv)})
	}
	out = append(out, botChecks(o, Bots(ctx, base, token, o.Timeout))...)
	isBot := func(id string) bool {
		return slices.ContainsFunc(cfg.AccountList, func(b config.Account) bool { return b.Tenant == tenant && b.ID == id && b.IsBot() })
	}
	// What the agent cannot work without fails the report.
	needs := func(id string) bool {
		if o.Account != "" {
			return id == o.Account
		}
		return slices.Contains(agent.Accounts, id)
	}
	var logins []Check
	if o.LoginState {
		// First: asking can connect an account, and shows whether its login
		// still counts.
		for _, id := range listed.Accounts {
			logins = append(logins, loginCheck(ctx, o, base, token, id, needs(id)))
		}
	} else {
		logins = []Check{{Name: "login state", Status: Skipped, Detail: "pass --login-state to ask (it may connect idle accounts)"}}
	}
	for _, a := range accountStates(ctx, base, token, o.Timeout) {
		// Bot connections are tracked by the bot reader, not the user connection meter.
		if isBot(a.Account) {
			continue
		}
		c := Check{Name: "status " + a.Account, Status: OK, Detail: "connected"}
		switch e := a.Ended; {
		case e != nil && e.Reason == engine.NeverSignedIn:
			c.Status, c.Detail, c.Next = Warn, e.Message, e.Action
		case e != nil:
			c.Status, c.Detail, c.Next, c.Required = Fail, e.Line(), e.Action, needs(a.Account)
		case !a.Connected:
			c.Status, c.Detail = Warn, "not connected now (an idle account connects when used)"
		}
		if a.LastError != "" && a.Ended == nil {
			c.Detail += ", last error " + a.LastError
		}
		if a.Floods > 0 {
			c.Detail += fmt.Sprintf(", %d flood waits in the last hour", a.Floods)
		}
		if a.ChatList != "" {
			c.Detail += ", chat list " + a.ChatList
		}
		out = append(out, c)
	}
	return append(out, logins...)
}

// loginCheck asks where an account's login stands.
func loginCheck(ctx context.Context, o Options, base, token, id string, needed bool) Check {
	var st engine.LoginState
	code, err := getJSON(ctx, base+"/admin/accounts/"+url.PathEscape(id)+"/login", token, o.Timeout, &st)
	c := Check{Name: "login " + id}
	switch {
	case err != nil:
		c.Status, c.Detail = Unavailable, err.Error()
	case code != http.StatusOK:
		c.Status, c.Detail = Fail, fmt.Sprintf("answered %d", code)
	case st.State == engine.LoginDone:
		c.Status, c.Detail = OK, "authorized"
	case st.State == engine.LoginFailed:
		c.Status, c.Detail, c.Required = Fail, st.Reason, needed
	case st.State == engine.LoginNone:
		c.Status, c.Detail, c.Required = Fail, "not signed in", needed
		c.Next = "gramux login " + id + ConfigArg(o.ConfigPath, o.Getenv)
	default:
		c.Status, c.Detail = Warn, st.State
		c.Next = "gramux login " + id + ConfigArg(o.ConfigPath, o.Getenv)
	}
	return c
}

// accountState is what /admin/status says of an account.
type accountState struct {
	Account   string `json:"account"`
	Connected bool   `json:"connected"`
	LastError string `json:"last_error"`
	Floods    int    `json:"flood_waits_last_hour"`
	ChatList  string `json:"chat_list"`
	Ended     *ended `json:"login_ended"`
}

type ended struct {
	Reason  string    `json:"reason"`
	Since   time.Time `json:"since"`
	Message string    `json:"message"`
	Action  string    `json:"action"`
}

// Line says what happened, when Gramux noticed, and Telegram's word for it.
func (e *ended) Line() string {
	return fmt.Sprintf("%s (%s, seen %s)", e.Message, e.Reason, e.Since.Local().Format("2006-01-02 15:04"))
}

func accountStates(ctx context.Context, base, token string, timeout time.Duration) []accountState {
	var got struct {
		Accounts []accountState `json:"accounts"`
	}
	if code, err := getJSON(ctx, base+"/admin/status", token, timeout, &got); err != nil || code != http.StatusOK {
		return nil
	}
	return got.Accounts
}

// AccessState is what /admin/status says of an access.
type AccessState struct {
	Name    string    `json:"name"`
	Digest  string    `json:"digest"`
	Expires time.Time `json:"expires_at"`
}

// Accesses are the accesses of the owner's tenant as a running service has
// them, or nil when it does not say.
func Accesses(ctx context.Context, base, owner string) []AccessState {
	var got struct {
		Accesses []AccessState `json:"accesses"`
	}
	if code, err := getJSON(ctx, base+"/admin/status", owner, 5*time.Second, &got); err != nil || code != http.StatusOK {
		return nil
	}
	return got.Accesses
}

func getJSON(ctx context.Context, u, token string, timeout time.Duration, v any) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := client(timeout).Do(req)
	if err != nil {
		return 0, errors.New(Unreachable(u, err))
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode == http.StatusOK {
		_ = json.Unmarshal(raw, v)
	}
	return res.StatusCode, nil
}

// bearer adds the token to every request of the MCP client.
type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

// ToolsResult is what an MCP check found.
type ToolsResult struct {
	Server   string
	Tools    []string
	Mutating []string // tools not marked read-only
}

// ListTools initializes an MCP session with token and lists its tools.
func ListTools(ctx context.Context, base, token, tools, account string, timeout time.Duration) (ToolsResult, int, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*timeout)
	defer cancel()
	q := url.Values{}
	if tools != "" {
		q.Set("tools", tools)
	}
	if account != "" {
		q.Set("account", account)
	}
	endpoint := base + "/mcp"
	if len(q) > 0 {
		endpoint += "?" + q.Encode()
	}
	// The status of the first answer tells an unknown token apart.
	status := 0
	hc := client(timeout)
	hc.Transport = statusRecorder{bearer{token, hc.Transport}, &status}
	c := mcp.NewClient(&mcp.Implementation{Name: version.Name + "-doctor", Version: version.Version}, nil)
	s, err := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: hc, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if err != nil {
		return ToolsResult{}, status, err
	}
	defer func() { _ = s.Close() }()
	var res ToolsResult
	if init := s.InitializeResult(); init != nil && init.ServerInfo != nil {
		res.Server = init.ServerInfo.Name + " " + init.ServerInfo.Version
	}
	list, err := s.ListTools(ctx, nil)
	if err != nil {
		return res, status, err
	}
	for _, t := range list.Tools {
		res.Tools = append(res.Tools, t.Name)
		if t.Annotations == nil || !t.Annotations.ReadOnlyHint {
			res.Mutating = append(res.Mutating, t.Name)
		}
	}
	sort.Strings(res.Tools)
	sort.Strings(res.Mutating)
	return res, status, nil
}

type statusRecorder struct {
	next   http.RoundTripper
	status *int
}

func (s statusRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := s.next.RoundTrip(r)
	if err == nil && (*s.status == 0 || res.StatusCode == http.StatusUnauthorized) {
		*s.status = res.StatusCode
	}
	return res, err
}

func mcpCheck(ctx context.Context, o Options, base, token, tools, account string, t config.Token) Check {
	c := Check{Name: "mcp", Required: true}
	res, status, err := ListTools(ctx, base, token, tools, account, o.Timeout)
	switch {
	case status == http.StatusUnauthorized:
		c.Status, c.Detail = Unauthorized, "the service rejects the token of "+t.Name
		c.Next = o.restart() + ", so that it reads the current configuration, then run doctor again"
		return c
	case err != nil:
		c.Status, c.Detail = Fail, err.Error()
		return c
	}
	c.Status = OK
	sel := tools
	if account != "" {
		sel += ", account " + account
	}
	c.Detail = fmt.Sprintf("%s: %d tools for %s (%s): %s", res.Server, len(res.Tools), t.Name, sel, strings.Join(res.Tools, ", "))
	if len(res.Tools) == 0 {
		c.Status, c.Detail = Fail, "the token's access offers no tools with --tools "+tools
		return c
	}
	if access.ReadOnlyScopes(t.Scopes) && len(res.Mutating) > 0 {
		c.Status = Fail
		c.Detail += "; read-only access unexpectedly offers " + strings.Join(res.Mutating, ", ")
	} else if len(res.Mutating) > 0 {
		c.Detail += "; tools that act: " + strings.Join(res.Mutating, ", ")
	} else {
		c.Detail += "; all read-only"
	}
	return c
}

// Summary is the compact state of an instance for status.
func Summary(ctx context.Context, o Options) (lines []string, failed bool) {
	path, timeout, getenv := o.ConfigPath, o.Timeout, o.Getenv
	add := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	cfg, err := config.Load(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			add("config     none yet at %s", path)
			add("next       gramux setup%s", ConfigArg(path, getenv))
			return lines, true
		}
		add("config     %s: %v", path, err)
		return lines, true
	}
	add("config     %s (engine %s)", path, cfg.Engine)
	light := cfg.Light()
	for _, a := range cfg.AccountList {
		mode := "normal"
		if light[accountKey(a)] {
			mode = "light"
		}
		var auth string
		switch {
		case a.IsBot():
			auth = "bot (token file " + a.BotToken + "; pair its owner with gramux login)"
			if _, err := os.Stat(a.BotToken); err != nil {
				auth = "bot, but its token file " + a.BotToken + " is missing"
			}
		case a.Session != nil && a.Session.TData != "":
			auth = "Telegram Desktop data (in place)"
		case a.Session != nil:
			auth = "session string file (in place)"
		case cfg.Engine == config.EngineFixture:
			auth = "fixture"
		default:
			file := filepath.Join(cfg.Sessions, a.Tenant, a.ID+".session")
			if _, err := os.Stat(file + ".imported"); err == nil {
				auth = "imported session"
			} else if _, err := os.Stat(file); err == nil {
				auth = "managed login, session saved"
			} else {
				auth = "managed login, not logged in yet"
			}
		}
		add("account    %s/%s: %s, %s mode", a.Tenant, a.ID, auth, mode)
	}
	for _, t := range cfg.Tokens {
		file := "token file missing"
		st, p, _ := configfile.CheckToken(path, t.Name, t.SHA256)
		switch st {
		case configfile.TokenMatches:
			file = "token " + p
		case configfile.TokenMismatch:
			file = "token file does not match"
		case configfile.TokenUnusable:
			file = "token file unusable"
		case configfile.TokenMissing:
			file = "no token file in " + configfile.TokenDir(path)
		}
		add("access     %s: %s/%s; %s; %s", t.Name, t.Tenant, strings.Join(t.Accounts, ","), access.Describe(t), file)
	}
	base := BaseURL(cfg.Listen)
	h := Probe(ctx, base, "/healthz", timeout)
	if h.Status != OK {
		add("service    %s", h.Detail)
		add("next       %s", o.start())
		return lines, false
	}
	r := Probe(ctx, base, "/readyz", timeout)
	add("service    %s: running, storage %s", base, r.Detail)
	seen := map[string]bool{}
	for _, a := range cfg.AccountList {
		if seen[a.Tenant] {
			continue
		}
		_, token := OwnerToken(path, cfg.Tokens, func(t config.Token) bool { return t.Tenant == a.Tenant && slices.Contains(t.Accounts, a.ID) })
		if token == "" {
			continue
		}
		seen[a.Tenant] = true
		for _, st := range accountStates(ctx, base, token, timeout) {
			if st.Ended == nil {
				continue
			}
			add("problem    %s/%s: %s", a.Tenant, st.Account, st.Ended.Line())
			add("           → %s", st.Ended.Action)
		}
		for _, check := range botChecks(Options{ConfigPath: path, Getenv: getenv}, Bots(ctx, base, token, timeout)) {
			add("%-10s %s/%s · %s", "bot", a.Tenant, strings.TrimPrefix(check.Name, "bot "), check.Detail)
		}
	}
	return lines, false
}

func accountKey(a config.Account) (k struct{ Tenant, User string }) {
	k.Tenant, k.User = a.Tenant, a.ID
	return k
}

type BotStatus struct {
	engine.BotHealth
	Account string
	Paired  bool
}

// Bots reads the status of the bots visible to this owner.
func Bots(ctx context.Context, base, token string, timeout time.Duration) []BotStatus {
	var got struct{ Bots []BotStatus }
	if token == "" {
		return nil
	}
	code, err := getJSON(ctx, base+"/admin/bots", token, timeout, &got)
	if err != nil || code != http.StatusOK {
		return nil
	}
	return got.Bots
}

func botChecks(o Options, bots []BotStatus) []Check {
	var out []Check
	for _, b := range bots {
		c := Check{Name: "bot " + b.Account}
		switch {
		case !b.Connected:
			c.Status, c.Detail = Fail, "not connected to Telegram"
			c.Next = "check the token file and the service log; only one process may run a bot token"
		case !b.Paired:
			c.Status, c.Detail = Warn, "@"+b.Username+" is connected but has no owner"
			c.Next = "gramux login " + b.Account + ConfigArg(o.ConfigPath, o.Getenv)
		default:
			heard := "no update since it connected " + ago(b.Since)
			if !b.LastUpdate.IsZero() {
				heard = "last update " + ago(b.LastUpdate)
			}
			c.Status, c.Detail = OK, "@"+b.Username+" connected "+ago(b.Since)+", paired; "+heard
		}
		out = append(out, c)
	}
	return out
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "at an unknown time"
	}
	return time.Since(t).Round(time.Second).String() + " ago"
}

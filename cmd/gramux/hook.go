package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/format"
	"github.com/i-Naji/gramux/internal/policy"
	"golang.org/x/sys/unix"
)

type hookState struct {
	ID    string    `json:"id"`
	Until time.Time `json:"until"`
}

func readHookState(file string) (hookState, error) {
	raw, err := os.ReadFile(file + ".hook")
	if errors.Is(err, os.ErrNotExist) {
		return hookState{}, nil
	}
	if err != nil {
		return hookState{}, err
	}
	var state hookState
	if checkPrivateFile(file+".hook") != fileFine || json.Unmarshal(raw, &state) != nil {
		return hookState{}, errors.New("invalid or shared hook state")
	}
	if !state.Until.IsZero() && !time.Now().Before(state.Until) {
		return hookState{}, nil
	}
	return state, nil
}

func (c *cli) hookCmd(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(c.out, help["hook"])
		return nil
	}
	cmd := args[0]
	if cmd == "install" || cmd == "uninstall" {
		return c.hookInstall(ctx, cmd, args[1:])
	}
	if cmd == "codex" || cmd == "claude" || cmd == "test" {
		if err := c.runHook(ctx, cmd, args[1:], connectHook); err != nil {
			if cmd == "test" {
				return err
			}
			fmt.Fprintln(c.errOut, "gramux hook:", strings.Join(strings.Fields(err.Error()), " "))
		}
		return nil
	}
	fs := c.flags("hook "+cmd, c.errOut)
	path := fs.String("config", "", "configuration file")
	var duration time.Duration
	if cmd == "on" {
		fs.DurationVar(&duration, "for", 0, "time to stay on")
	}
	if done, err := parse(fs, args[1:]); done {
		return err
	}
	file, err := c.configPath(*path)
	if err != nil {
		return err
	}
	if fs.NArg() != 0 || duration < 0 {
		return errors.New("invalid hook arguments")
	}
	switch cmd {
	case "on", "off":
		var state hookState
		if cmd == "on" {
			state.ID = rand.Text()
			if duration > 0 {
				state.Until = time.Now().Add(duration)
			}
		}
		raw, _ := json.Marshal(state)
		if err := configfile.WriteAtomic(file+".hook", raw, 0600); err != nil {
			return err
		}
	case "status":
	default:
		return errors.New("unknown hook command, see gramux help hook")
	}
	state, err := readHookState(file)
	if err != nil {
		return err
	}
	switch {
	case state.ID == "":
		fmt.Fprintln(c.out, "off")
	case state.Until.IsZero():
		fmt.Fprintln(c.out, "on")
	default:
		fmt.Fprintln(c.out, "on until", state.Until.Format(time.RFC3339))
	}
	return nil
}

func (c *cli) runHook(ctx context.Context, cmd string, args []string, connect func(string, string) (*hookClient, error)) error {
	test := cmd == "test"
	if test {
		cmd = "claude"
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			cmd, args = args[0], args[1:]
		}
	}
	output := io.Discard
	if test {
		output = c.out
	}
	fs := c.flags("hook "+cmd, output)
	path := fs.String("config", "", "configuration file")
	name := fs.String("access", "hook", "access name")
	wait := fs.Duration("wait", 5*time.Minute, "maximum wait")
	if done, err := parse(fs, args); done {
		return err
	}
	if fs.NArg() != 0 || *wait <= 0 || *wait > 9*time.Minute || (cmd != "claude" && cmd != "codex") {
		return errors.New("use claude or codex and a positive --wait up to 9m")
	}
	file, err := c.configPath(*path)
	if err != nil {
		return err
	}
	state, err := readHookState(file)
	if err != nil {
		return err
	}
	if state.ID == "" {
		if test {
			return fmt.Errorf("off, run gramux hook on%s first", diag.ConfigArg(file, c.getenv))
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, *wait)
	defer cancel()
	if !state.Until.IsZero() {
		var end context.CancelFunc
		ctx, end = context.WithDeadline(ctx, state.Until)
		defer end()
	}
	parent := os.Getppid()
	active := func() bool {
		current, err := readHookState(file)
		return err == nil && current.ID == state.ID && parent == os.Getppid() && !closedHookPipe(c.out)
	}
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if !active() {
					cancel()
					return
				}
			}
		}
	}()
	var session *hookClient
	ask := func(ctx context.Context, card hookCard) (app.AskView, error) {
		if session == nil {
			s, err := connect(file, *name)
			if err != nil {
				return app.AskView{}, err
			}
			session = s
		}
		return askHook(ctx, session, card)
	}
	if test {
		return c.tryHook(ctx, cmd, ask)
	}
	var event hookEvent
	const limit = 1 << 20
	var raw []byte
	read := make(chan error, 1)
	go func() {
		var err error
		raw, err = io.ReadAll(io.LimitReader(c.in, limit+1))
		read <- err
	}()
	select {
	case err = <-read:
	case <-ctx.Done():
		return ctx.Err()
	}
	if err != nil || len(raw) > limit || !utf8.Valid(raw) || json.Unmarshal(raw, &event) != nil {
		return errors.New("invalid or oversized hook input")
	}
	out, err := decideHook(ctx, cmd, event, ask)
	if err != nil {
		return err
	}
	if len(out) > 0 && ctx.Err() == nil && active() {
		_, err = fmt.Fprintln(c.out, string(out))
	}
	return err
}

// EOF after a complete event is ordinary. The client can also close its
// reader of the decision pipe while a question is outstanding.
func closedHookPipe(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return true
	}
	if info.Mode()&(os.ModeNamedPipe|os.ModeSocket) == 0 {
		return false
	}
	p := []unix.PollFd{{Fd: int32(f.Fd()), Events: unix.POLLOUT}}
	_, err = unix.Poll(p, 0)
	return err == nil && p[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0
}

type hookClient struct {
	url, token string
	http       *http.Client
}

// Use stateless requests. Closing a pending ask must not trap cancel_ask
// behind it on the same MCP session.
func (s *hookClient) call(ctx context.Context, name string, args any) (app.AskView, error) {
	msg, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	if err != nil {
		return app.AskView{}, err
	}
	raw, err := forward(ctx, s.http, s.url, s.token, "", "", json.RawMessage("1"), head{Method: "tools/call"}, msg)
	if err != nil {
		return app.AskView{}, err
	}
	var res struct {
		Error  json.RawMessage
		Result *struct {
			IsError           bool
			StructuredContent app.AskView
		}
	}
	if json.Unmarshal(raw, &res) != nil || res.Error != nil || res.Result == nil || res.Result.IsError {
		return app.AskView{}, fmt.Errorf("%s failed", name)
	}
	return res.Result.StructuredContent, nil
}

func connectHook(file, name string) (*hookClient, error) {
	doc, err := configfile.Open(file)
	if err != nil {
		return nil, err
	}
	cfg, err := doc.Check()
	if err != nil {
		return nil, err
	}
	path, err := configfile.TokenPath(file, name)
	if err != nil {
		return nil, err
	}
	token, err := configfile.ReadToken(path)
	if err != nil {
		return nil, err
	}
	p, err := cfg.Authenticate(token)
	if err != nil || p.Access != name || !p.Grant.Can(policy.ScopeAsk) {
		return nil, errors.New("invalid hook access")
	}
	hc := &http.Client{
		Timeout:       55 * time.Second,
		Transport:     &http.Transport{DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &hookClient{diag.BaseURL(cfg.Listen) + "/mcp", token, hc}, nil
}

func askHook(ctx context.Context, s *hookClient, card hookCard) (app.AskView, error) {
	deadline, _ := ctx.Deadline()
	in := app.Ask{
		Question: card.body, Options: card.options, Format: format.HTML,
		IdempotencyKey: rand.Text(), ButtonsOnly: card.question == "",
		ExpiresSeconds: max(1, int(time.Until(deadline).Seconds())),
	}
	var id int
	answered := false
	cancelCard := sync.OnceFunc(func() {
		// Expiry belongs to the service. A cancel at the deadline can race
		// its clock and replace "Not answered" with "Cancelled".
		if ctx.Err() == context.DeadlineExceeded {
			return
		}
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer stop()
		_, _ = s.call(cleanup, "cancel_ask", map[string]string{"idempotency_key": in.IdempotencyKey})
	})
	stop := context.AfterFunc(ctx, cancelCard)
	defer func() {
		if !stop() || !answered {
			cancelCard()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return app.AskView{}, err
		}
		if len(card.options) > 0 {
			in.WaitSeconds = min(app.MaxChatWait, max(1, int(math.Ceil(time.Until(deadline).Seconds()))))
		}
		v, err := s.call(ctx, "ask_owner", in)
		if ctx.Err() != nil {
			return app.AskView{}, ctx.Err()
		}
		if err != nil {
			return app.AskView{}, err
		}
		if v.AskID <= 0 || id != 0 && v.AskID != id {
			return app.AskView{}, errors.New("ask_owner failed or returned a different question")
		}
		id = v.AskID
		if len(card.options) == 0 || v.State != "waiting" {
			answered = v.State == "answered" || v.State == "closed"
			return v, nil
		}
	}
}

func (c *cli) tryHook(ctx context.Context, client string, ask hookAsk) error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	fmt.Fprintln(c.out, "Practice only. No command will run. The question and plan are Claude examples.")
	for _, example := range []struct{ client, tool, input, hint, yes, no string }{
		{client, "Bash", `{"command":"echo 'Gramux hook test'"}`, "Press Allow once.", "The client would run the command once.", "The client would deny the command."},
		{"claude", "AskUserQuestion", `{"questions":[{"question":"Tea or coffee?","options":[{"label":"Tea","description":"A calm, lighter pick."},{"label":"Coffee","description":"A stronger pick."}]}]}`, "Press Coffee or reply in your own words.", "Claude would use your answer", ""},
		{"claude", "ExitPlanMode", `{"plan":"**Check the change**\n1. Read the file.\n2. Run the tests."}`, "Press Reject.", "Claude would start the plan. Its own settings decide which commands ask again.", "Claude would stay in plan mode."},
	} {
		fmt.Fprintln(c.out, example.hint)
		e := hookEvent{Event: permissionEvent, CWD: dir, Tool: example.tool, Input: json.RawMessage(example.input)}
		out, err := decideHook(ctx, example.client, e, ask)
		if err != nil || len(out) == 0 {
			fmt.Fprintln(c.out, "The client would ask in the terminal.")
			return err
		}
		var answer struct {
			Output struct {
				Decision struct {
					Behavior string
					Input    struct{ Answers map[string]string } `json:"updatedInput"`
				}
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(out, &answer); err != nil {
			return err
		}
		decision := answer.Output.Decision
		if decision.Behavior == "deny" {
			fmt.Fprintln(c.out, example.no)
		} else if len(decision.Input.Answers) > 0 {
			for _, text := range decision.Input.Answers {
				fmt.Fprintf(c.out, "%s %q.\n", example.yes, text)
			}
		} else {
			fmt.Fprintln(c.out, example.yes)
		}
	}
	return nil
}

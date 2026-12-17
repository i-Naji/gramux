// Package clients registers the stdio launcher with agent clients: Codex
// and Claude Code through their own commands, Cursor by merging its user
// JSON file, and any other client through printed instructions. A
// registration carries the launcher's absolute path and arguments, never a
// token: the token stays in its private file.
package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/private"
)

// DefaultName is the registration's name: agents are asked for Telegram.
const DefaultName = "telegram"

// Registration is one launcher entry.
type Registration struct {
	Name      string   // the client's name for it
	Command   string   // absolute path of the executable
	Args      []string // arguments, starting with "mcp"
	TokenFile string   // absolute path of the caller's token file
	URL       string   // the service's MCP endpoint
}

// Argv is the command line, as an array.
func (r Registration) Argv() []string { return append([]string{r.Command}, r.Args...) }

// Errors a client reports.
var (
	ErrMissing     = errors.New("client command not found")
	ErrConflict    = errors.New("another server is registered under this name")
	ErrUnsupported = errors.New("client configuration not supported")
)

// Options adjust Add and Remove.
type Options struct {
	DryRun bool // say what would be done and do nothing
	// Replace lets Add replace, and Remove remove, an entry under the
	// name that this tool did not make.
	Replace bool
}

// Outcome says what happened.
type Outcome struct {
	Done    bool     // something changed
	Message string   // one line for the person
	Steps   []string // what was or would be run or written
}

// Client is one kind of agent client.
type Client interface {
	ID() string
	Add(ctx context.Context, r Registration, o Options) (Outcome, error)
	// Remove takes the registration the name should have, to recognise
	// its own entry.
	Remove(ctx context.Context, r Registration, o Options) (Outcome, error)
}

// Runner runs client commands. Its fields can be replaced in tests.
type Runner struct {
	LookPath func(file string) (string, error)
	// Run runs path with args and returns what it wrote and its exit code;
	// err is set only when it could not run.
	Run func(ctx context.Context, path string, args []string) (stdout, stderr []byte, code int, err error)
}

// System runs real commands, each within a minute.
func System() Runner {
	return Runner{
		LookPath: exec.LookPath,
		Run: func(ctx context.Context, path string, args []string) ([]byte, []byte, int, error) {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			cmd, err := command(ctx, path, args)
			if err != nil {
				return nil, nil, -1, err
			}
			cmd.WaitDelay = 5 * time.Second // for what it started itself
			var out, errOut bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &errOut
			err = cmd.Run()
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return out.Bytes(), errOut.Bytes(), exit.ExitCode(), nil
			}
			if err != nil {
				return nil, nil, -1, err
			}
			return out.Bytes(), errOut.Bytes(), 0, nil
		},
	}
}

// IDs are the clients with an adapter.
var IDs = []string{"codex", "claude", "cursor"}

// New returns the adapter for id. cursorFile, when set, replaces Cursor's
// user file; home is the home directory.
func New(id string, run Runner, home, cursorFile string) (Client, error) {
	switch id {
	case "codex":
		return &cliClient{id: "codex", bin: "codex", run: run, json: true}, nil
	case "claude":
		return &cliClient{id: "claude", bin: "claude", run: run, scope: []string{"--scope", "user"}}, nil
	case "cursor":
		if cursorFile == "" {
			if home == "" {
				return nil, errors.New("cannot find the home directory for Cursor's mcp.json; pass --file")
			}
			cursorFile = filepath.Join(home, ".cursor", "mcp.json")
		}
		return &cursorClient{path: cursorFile}, nil
	}
	return nil, fmt.Errorf("unknown client %q; choose %s, or manual for instructions", id, strings.Join(IDs, ", "))
}

// Only recognise the stdio launcher. An unrelated command may mention
// gramux in a path, environment variable or even the server name.
func ours(r Registration, command string, args []string) bool {
	return command != "" && (command == r.Command || strings.TrimSuffix(filepath.Base(command), ".exe") == "gramux") &&
		len(args) > 0 && args[0] == "mcp"
}

func same(r Registration, command string, args []string) bool {
	return command == r.Command && slices.Equal(args, r.Args)
}

// cliClient drives a client's own "mcp" subcommands.
type cliClient struct {
	id, bin string
	run     Runner
	scope   []string // passed to add and remove
	json    bool     // "mcp get NAME --json" describes the entry
}

func (c *cliClient) ID() string { return c.id }

func (c *cliClient) find() (string, error) {
	path, err := c.run.LookPath(c.bin)
	if err != nil {
		return "", fmt.Errorf("%w: %s is not on PATH", ErrMissing, c.bin)
	}
	return path, nil
}

// entry is what the client says is registered under the name.
type entry struct {
	exists  bool
	command string
	args    []string
	// Claude Code renders the arguments on one line, without quoting.
	argsLine string
}

func (c *cliClient) inspect(ctx context.Context, bin, name string) (entry, error) {
	args := []string{"mcp", "get", name}
	if c.json {
		args = append(args, "--json")
	}
	out, stderr, code, err := c.run.Run(ctx, bin, args)
	if err != nil {
		return entry{}, fmt.Errorf("run %s: %w", c.bin, err)
	}
	if code != 0 {
		// A failed lookup (e.g. invalid config or an older CLI) must not
		// be mistaken for permission to overwrite a registration.
		if code == 1 && (bytes.Contains(out, []byte("No MCP server named")) || bytes.Contains(stderr, []byte("No MCP server named"))) {
			return entry{}, nil
		}
		return entry{}, fmt.Errorf("cannot inspect %s registration (exit %d); check %s mcp get %s", c.bin, code, c.bin, name)
	}
	e := entry{exists: true}
	if c.json {
		type launcher struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		}
		var v struct {
			launcher
			Transport *launcher `json:"transport"`
		}
		if json.Unmarshal(out, &v) != nil {
			return entry{}, fmt.Errorf("%w: invalid response from %s mcp get", ErrUnsupported, c.bin)
		}
		if v.Transport != nil {
			v.launcher = *v.Transport
		}
		e.command, e.args = v.Command, v.Args
	} else {
		for line := range strings.Lines(string(out)) {
			key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
			switch key {
			case "Command":
				e.command = strings.TrimSpace(value)
			case "Args":
				e.argsLine = strings.TrimSpace(value)
			}
		}
	}
	return e, nil
}

func (e entry) judge(r Registration) (isSame, isOurs bool) {
	if e.argsLine != "" {
		return e.command == r.Command && e.argsLine == strings.Join(r.Args, " "), ours(r, e.command, strings.Fields(e.argsLine))
	}
	return same(r, e.command, e.args), ours(r, e.command, e.args)
}

func (c *cliClient) addArgs(r Registration) []string {
	args := append([]string{"mcp", "add"}, c.scope...)
	args = append(args, r.Name, "--")
	return append(args, r.Argv()...)
}

func (c *cliClient) removeArgs(name string) []string {
	args := append([]string{"mcp", "remove"}, c.scope...)
	return append(args, name)
}

func show(bin string, args []string) string {
	parts := []string{configfile.Quote(bin)}
	for _, a := range args {
		parts = append(parts, configfile.Quote(a))
	}
	return strings.Join(parts, " ")
}

func (c *cliClient) exec(ctx context.Context, bin string, args []string) error {
	_, errOut, code, err := c.run.Run(ctx, bin, args)
	if err != nil {
		return fmt.Errorf("run %s: %w", c.bin, err)
	}
	if code != 0 {
		msg := strings.TrimSpace(string(errOut))
		if len(msg) > 400 {
			msg = msg[:400] + "…"
		}
		if msg == "" {
			msg = "no message"
		}
		return fmt.Errorf("%s exited with %d: %s", show(c.bin, args), code, msg)
	}
	return nil
}

func (c *cliClient) Add(ctx context.Context, r Registration, o Options) (Outcome, error) {
	bin, err := c.find()
	if err != nil {
		return Outcome{}, err
	}
	e, err := c.inspect(ctx, bin, r.Name)
	if err != nil {
		return Outcome{}, err
	}
	add := c.addArgs(r)
	var steps []string
	if e.exists {
		isSame, isOurs := e.judge(r)
		switch {
		case isSame:
			return Outcome{Message: fmt.Sprintf("%s already has %s registered as it should be", c.id, r.Name)}, nil
		case !isOurs && !o.Replace:
			return Outcome{}, fmt.Errorf("%w: %s has a %q server that gramux did not register; choose another --name or pass --replace", ErrConflict, c.id, r.Name)
		}
		steps = append(steps, show(c.bin, c.removeArgs(r.Name)))
	}
	steps = append(steps, show(c.bin, add))
	if o.DryRun {
		return Outcome{Message: "would run", Steps: steps}, nil
	}
	if _, err := command(ctx, bin, add); err != nil { // before the old entry goes
		return Outcome{Steps: steps}, err
	}
	if e.exists {
		if err := c.exec(ctx, bin, c.removeArgs(r.Name)); err != nil {
			return Outcome{Steps: steps}, err
		}
	}
	if err := c.exec(ctx, bin, add); err != nil {
		if e.exists {
			err = fmt.Errorf("%w; the old %q entry was removed, so register again with the command above", err, r.Name)
		}
		return Outcome{Steps: steps}, err
	}
	verb := "registered"
	if e.exists {
		verb = "updated"
	}
	return Outcome{Done: true, Message: fmt.Sprintf("%s: %s %s", c.id, verb, r.Name), Steps: steps}, nil
}

func (c *cliClient) Remove(ctx context.Context, r Registration, o Options) (Outcome, error) {
	bin, err := c.find()
	if err != nil {
		return Outcome{}, err
	}
	e, err := c.inspect(ctx, bin, r.Name)
	if err != nil {
		return Outcome{}, err
	}
	if !e.exists {
		return Outcome{Message: fmt.Sprintf("%s has no %q server; nothing to remove", c.id, r.Name)}, nil
	}
	if _, isOurs := e.judge(r); !isOurs && !o.Replace {
		return Outcome{}, fmt.Errorf("%w: %s's %q server was not registered by gramux; pass --force to remove it anyway", ErrConflict, c.id, r.Name)
	}
	steps := []string{show(c.bin, c.removeArgs(r.Name))}
	if o.DryRun {
		return Outcome{Message: "would run", Steps: steps}, nil
	}
	if err := c.exec(ctx, bin, c.removeArgs(r.Name)); err != nil {
		return Outcome{Steps: steps}, err
	}
	return Outcome{Done: true, Message: fmt.Sprintf("%s: removed %s", c.id, r.Name), Steps: steps}, nil
}

// cursorClient merges the launcher into Cursor's mcp.json.
type cursorClient struct{ path string }

func (c *cursorClient) ID() string { return "cursor" }

func (c *cursorClient) open() (*configfile.Object, *configfile.Object, fs.FileMode, bool, error) {
	fi, err := os.Lstat(c.path)
	perm := fs.FileMode(0o600)
	exists := err == nil
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return &configfile.Object{}, &configfile.Object{}, perm, false, nil
	case err != nil:
		return nil, nil, 0, false, err
	case fi.Mode()&fs.ModeSymlink != 0:
		return nil, nil, 0, false, fmt.Errorf("%w: %s is a symbolic link; edit it yourself or pass --file", ErrUnsupported, c.path)
	case !fi.Mode().IsRegular():
		return nil, nil, 0, false, fmt.Errorf("%w: %s is not a regular file", ErrUnsupported, c.path)
	}
	perm = fi.Mode().Perm()
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return nil, nil, 0, false, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return &configfile.Object{}, &configfile.Object{}, perm, exists, nil
	}
	root, err := configfile.ParseObject(raw)
	if err != nil {
		return nil, nil, 0, false, fmt.Errorf("%w: %s is not plain JSON (%v); add the entry yourself", ErrUnsupported, c.path, err)
	}
	servers, err := root.Child("mcpServers")
	if err != nil {
		return nil, nil, 0, false, fmt.Errorf("%w: %s: mcpServers is not an object", ErrUnsupported, c.path)
	}
	return root, servers, perm, exists, nil
}

func (c *cursorClient) current(servers *configfile.Object, name string) (*configfile.Object, string, []string, bool, error) {
	if !servers.Has(name) {
		return nil, "", nil, false, nil
	}
	e, err := servers.Child(name)
	if err != nil {
		return nil, "", nil, true, fmt.Errorf("%w: %s: mcpServers.%s is not an object", ErrUnsupported, c.path, name)
	}
	var cmd string
	var args []string
	_ = e.Get("command", &cmd)
	_ = e.Get("args", &args)
	return e, cmd, args, true, nil
}

func (c *cursorClient) write(root *configfile.Object, perm fs.FileMode, existed bool) (string, error) {
	raw, err := root.Indented()
	if err != nil {
		return "", err
	}
	if err := private.MkdirAll(filepath.Dir(c.path)); err != nil {
		return "", err
	}
	backup := ""
	if existed {
		if backup, err = configfile.Backup(c.path, time.Now()); err != nil {
			return "", err
		}
	}
	return backup, configfile.WriteAtomic(c.path, raw, perm)
}

func (c *cursorClient) Add(_ context.Context, r Registration, o Options) (Outcome, error) {
	root, servers, perm, existed, err := c.open()
	if err != nil {
		return Outcome{}, err
	}
	e, cmd, args, exists, err := c.current(servers, r.Name)
	if err != nil {
		return Outcome{}, err
	}
	if exists {
		if same(r, cmd, args) {
			return Outcome{Message: fmt.Sprintf("cursor already has %s registered as it should be in %s", r.Name, c.path)}, nil
		}
		if !ours(r, cmd, args) && !o.Replace {
			return Outcome{}, fmt.Errorf("%w: %s has a %q server that gramux did not register; choose another --name or pass --replace", ErrConflict, c.path, r.Name)
		}
	}
	if !exists || !ours(r, cmd, args) {
		e = &configfile.Object{}
	}
	// Other fields of our own entry, such as env or disabled, stay.
	if err := e.Set("command", r.Command); err != nil {
		return Outcome{}, err
	}
	if err := e.Set("args", r.Args); err != nil {
		return Outcome{}, err
	}
	if err := servers.SetChild(r.Name, e); err != nil {
		return Outcome{}, err
	}
	if err := root.SetChild("mcpServers", servers); err != nil {
		return Outcome{}, err
	}
	steps := []string{fmt.Sprintf("set mcpServers.%s in %s", r.Name, c.path)}
	if o.DryRun {
		return Outcome{Message: "would write", Steps: steps}, nil
	}
	backup, err := c.write(root, perm, existed)
	if err != nil {
		return Outcome{Steps: steps}, err
	}
	if backup != "" {
		steps = append(steps, "previous file saved as "+backup)
	}
	verb := "registered"
	if exists {
		verb = "updated"
	}
	return Outcome{Done: true, Message: fmt.Sprintf("cursor: %s %s in %s", verb, r.Name, c.path), Steps: steps}, nil
}

func (c *cursorClient) Remove(_ context.Context, r Registration, o Options) (Outcome, error) {
	root, servers, perm, existed, err := c.open()
	if err != nil {
		return Outcome{}, err
	}
	_, cmd, args, exists, err := c.current(servers, r.Name)
	if err != nil {
		return Outcome{}, err
	}
	if !exists {
		return Outcome{Message: fmt.Sprintf("%s has no %q server; nothing to remove", c.path, r.Name)}, nil
	}
	if !ours(r, cmd, args) && !o.Replace {
		return Outcome{}, fmt.Errorf("%w: the %q server in %s was not registered by gramux; pass --force to remove it anyway", ErrConflict, r.Name, c.path)
	}
	servers.Delete(r.Name)
	if err := root.SetChild("mcpServers", servers); err != nil {
		return Outcome{}, err
	}
	steps := []string{fmt.Sprintf("delete mcpServers.%s from %s", r.Name, c.path)}
	if o.DryRun {
		return Outcome{Message: "would write", Steps: steps}, nil
	}
	backup, err := c.write(root, perm, existed)
	if err != nil {
		return Outcome{Steps: steps}, err
	}
	if backup != "" {
		steps = append(steps, "previous file saved as "+backup)
	}
	return Outcome{Done: true, Message: fmt.Sprintf("cursor: removed %s from %s", r.Name, c.path), Steps: steps}, nil
}

// Manual is the registration written out for a client: Codex TOML, Claude
// Code's command or the mcpServers JSON that Cursor and most others read.
// Without a client it is all of them, and direct HTTP. It never contains the
// token.
func Manual(r Registration, client string) string {
	var b strings.Builder
	q := func(s string) string {
		raw, _ := json.Marshal(s)
		return string(raw)
	}
	if client == "" || client == "codex" {
		args := make([]string, len(r.Args))
		for i, a := range r.Args {
			args[i] = q(a)
		}
		fmt.Fprintf(&b, "Codex (~/.codex/config.toml):\n\n[mcp_servers.%s]\ncommand = %s\nargs = [%s]\n\n", r.Name, q(r.Command), strings.Join(args, ", "))
	}
	if client == "" || client == "claude" {
		fmt.Fprintf(&b, "Claude Code:\n\n%s\n\n", show("claude", append([]string{"mcp", "add", "--scope", "user", r.Name, "--"}, r.Argv()...)))
	}
	if client == "" || client == "cursor" {
		entry := map[string]any{"mcpServers": map[string]any{r.Name: map[string]any{"command": r.Command, "args": r.Args}}}
		var j bytes.Buffer
		enc := json.NewEncoder(&j)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		_ = enc.Encode(entry)
		fmt.Fprintf(&b, "Cursor (~/.cursor/mcp.json) and other clients that read mcpServers JSON:\n\n%s\n", j.String())
	}
	if client == "" {
		fmt.Fprintf(&b, "Clients that speak Streamable HTTP directly:\n\n  URL:    %s\n  Header: Authorization: Bearer <the contents of %s>\n", r.URL, r.TokenFile)
		fmt.Fprintf(&b, "\nKeep the token in its file; do not paste it into a client's configuration if the client can read it from a file or the launcher above.\n")
	}
	return b.String()
}

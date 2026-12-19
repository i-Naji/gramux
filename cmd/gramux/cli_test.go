package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/clients"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/engine"
)

// world is a private home with a fake PATH of client commands. Its paths
// have spaces in them on purpose.
type world struct {
	t    *testing.T
	home string
	bin  string // fake client commands
	exe  string // what registrations launch
	env  map[string]string
	cfg  string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	root := filepath.Join(t.TempDir(), "my home")
	w := &world{t: t, home: root, bin: filepath.Join(root, "fake bin"), exe: filepath.Join(root, "apps dir", "gramux")}
	for _, d := range []string{w.home, w.bin, filepath.Dir(w.exe)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w.cfg = filepath.Join(w.home, "conf dir", "config.json")
	w.env = map[string]string{"HOME": w.home}
	return w
}

// cli returns a command line reading input; interactive pretends stdin is
// a terminal.
func (w *world) cli(input string, interactive bool) (*cli, *bytes.Buffer) {
	var out bytes.Buffer
	sys := clients.System()
	return &cli{
		in: strings.NewReader(input), out: &out, errOut: &out,
		getenv: func(k string) string { return w.env[k] },
		exe:    func() (string, error) { return w.exe, nil },
		runner: clients.Runner{
			LookPath: func(file string) (string, error) {
				p := filepath.Join(w.bin, file)
				if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
					return p, nil
				}
				return "", exec.ErrNotFound
			},
			Run: func(ctx context.Context, path string, args []string) ([]byte, []byte, int, error) {
				if raw, err := os.ReadFile(path); err == nil && strings.HasPrefix(string(raw), fakeMark) {
					out, errOut, code := fakeMCP(strings.TrimPrefix(string(raw), fakeMark), args)
					return []byte(out), []byte(errOut), code, nil
				}
				return sys.Run(ctx, path, args)
			},
		},
		interactive: interactive, now: time.Now,
		// Tests never touch the real service manager.
		services: func() (serviceManager, error) { return nil, errors.New("no service manager in tests") },
	}, &out
}

// run runs a command and returns its output and error.
func (w *world) run(args ...string) (string, error) {
	w.t.Helper()
	c, out := w.cli("", false)
	err := c.run(context.Background(), args)
	return out.String(), err
}

// must runs a command that has to succeed.
func (w *world) must(args ...string) string {
	w.t.Helper()
	out, err := w.run(args...)
	if err != nil {
		w.t.Fatalf("gramux %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func (w *world) load() *config.Config {
	w.t.Helper()
	cfg, err := config.Load(w.cfg)
	if err != nil {
		w.t.Fatal(err)
	}
	return cfg
}

func (w *world) token(name string) config.Token {
	w.t.Helper()
	for _, t := range w.load().Tokens {
		if t.Name == name {
			return t
		}
	}
	w.t.Fatalf("no token %s", name)
	return config.Token{}
}

func (w *world) tokenFile(name string) string {
	p, err := configfile.TokenPath(w.cfg, name)
	if err != nil {
		w.t.Fatal(err)
	}
	return p
}

func mode(t *testing.T, p string) fs.FileMode {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// fakeClient writes a client command that keeps its registrations as files
// under its state directory and answers "mcp get" as the real one does:
// codex as JSON with --json, claude as text with Command: and Args: lines,
// and both with exit 1 and "No MCP server named 'NAME' found." on stderr for
// an unknown name.
func (w *world) fakeClient(name string) string {
	w.t.Helper()
	state := filepath.Join(w.home, "fake state", name)
	if err := os.MkdirAll(state, 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.bin, name), []byte(fakeMark+state), 0o755); err != nil {
		w.t.Fatal(err)
	}
	return state
}

const fakeMark = "fake client with its state in "

// fakeMCP is the "mcp" command of a client that keeps its servers as files in
// state: NAME.cmd, and NAME.args with one to a line.
func fakeMCP(state string, args []string) (out, errOut string, code int) {
	calls, err := os.OpenFile(filepath.Join(state, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err.Error(), 2
	}
	fmt.Fprintln(calls, strings.Join(args, " "))
	_ = calls.Close()
	if len(args) < 2 || args[0] != "mcp" {
		return "", "unexpected arguments", 2
	}
	sub, rest := args[1], args[2:]
	if len(rest) > 1 && rest[0] == "--scope" {
		rest = rest[2:]
	}
	name, rest := rest[0], rest[1:]
	cmdFile, argsFile := filepath.Join(state, name+".cmd"), filepath.Join(state, name+".args")
	cmd, err := os.ReadFile(cmdFile)
	if sub != "add" && err != nil {
		return "", "No MCP server named '" + name + "' found.", 1
	}
	switch sub {
	case "get":
		raw, _ := os.ReadFile(argsFile)
		list := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		if len(rest) > 0 && rest[0] == "--json" {
			data, err := json.Marshal(map[string]any{"name": name, "enabled": true, "transport": map[string]any{"type": "stdio", "command": string(cmd), "args": list, "env": nil}})
			if err != nil {
				return "", err.Error(), 2
			}
			return string(data) + "\n", "", 0
		}
		return fmt.Sprintf("%s:\n  Scope: User config (available in all your projects)\n  Status: ✓ Connected\n  Type: stdio\n  Command: %s\n  Args: %s\n  Environment:\n\n", name, cmd, strings.Join(list, " ")), "", 0
	case "add":
		if err == nil {
			return "", "MCP server " + name + " already exists", 1
		}
		if len(rest) < 2 || rest[0] != "--" {
			return "", "missing --", 2
		}
		if err := errors.Join(os.WriteFile(cmdFile, []byte(rest[1]), 0o600), os.WriteFile(argsFile, []byte(strings.Join(rest[2:], "\n")+"\n"), 0o600)); err != nil {
			return "", err.Error(), 2
		}
	case "remove":
		if err := errors.Join(os.Remove(cmdFile), os.Remove(argsFile)); err != nil {
			return "", err.Error(), 2
		}
	}
	return "", "", 0
}

// registered returns a fake client's entry: command and args.
func registered(t *testing.T, state, name string) (string, []string, bool) {
	t.Helper()
	cmd, err := os.ReadFile(filepath.Join(state, name+".cmd"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(state, name+".args"))
	if err != nil {
		t.Fatal(err)
	}
	return string(cmd), strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n"), true
}

func calls(t *testing.T, state string) []string {
	raw, err := os.ReadFile(filepath.Join(state, "calls"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// freePort returns a loopback address nobody listens on now.
func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

func backups(t *testing.T, cfg string) []string {
	t.Helper()
	m, err := filepath.Glob(cfg + ".bak-*")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func contains(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
}

func fileText(t *testing.T, p string) string {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func accountOf(tenant, id string) engine.Account { return engine.Account{Tenant: tenant, User: id} }

func TestExpiresReadsSpansAndTimes(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	for in, want := range map[string]string{"24h": "2026-12-15T10:00:00Z", "7d": "2026-12-21T10:00:00Z", "2027-01-31T18:00:00Z": "2027-01-31T18:00:00Z"} {
		if got, err := expiresAt(in, now); err != nil || got.Format(time.RFC3339) != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"-1h", "0d", "2020-01-01T00:00:00Z", "soon"} {
		if _, err := expiresAt(in, now); err == nil {
			t.Errorf("%s accepted", in)
		}
	}
}

// One name can be in several tenants. A command about it acts on the one that
// was meant, or asks.
func TestACommandOnANameOfTwoTenantsNeedsTheTenant(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--listen", "127.0.0.1:0", "--non-interactive", "--live", "--config", w.cfg, "--account", "main", "--qr", "--chats", "user:1")
	w.must("account", "add", "guest", "--config", w.cfg, "--tenant", "work", "--qr")
	w.must("access", "add", "claude", "--config", w.cfg, "--account", "main", "--chats", "user:1")
	// The same name in the other tenant, written by hand with its own token.
	hash := config.Hash("gmx_other")
	raw, err := os.ReadFile(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(raw), `"tokens": [`, `"tokens": [
    {"name": "claude", "sha256": "`+hash+`", "tenant": "work", "accounts": ["guest"], "scopes": ["chats"]},`, 1)
	if err := os.WriteFile(w.cfg, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	of := func(tenant string) (config.Token, bool) {
		for _, a := range w.load().Tokens {
			if a.Name == "claude" && a.Tenant == tenant {
				return a, true
			}
		}
		return config.Token{}, false
	}
	home, _ := of("home")
	for _, args := range [][]string{
		{"access", "revoke", "claude"},
		{"access", "add", "claude", "--account", "guest", "--chats", "user:7", "--replace-access"},
	} {
		if out, err := w.run(append(args, "--config", w.cfg)...); err == nil || !strings.Contains(err.Error(), "--tenant") || !strings.Contains(err.Error(), "home") || !strings.Contains(err.Error(), "work") {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
	// The token file is the one of home's: work's may not take it.
	if _, err := w.run("access", "add", "claude", "--config", w.cfg, "--tenant", "work", "--account", "guest", "--chats", "user:7", "--replace-access", "--rotate"); err == nil || !strings.Contains(err.Error(), "home") {
		t.Errorf("rotating over the other's token file: %v", err)
	}
	if now, _ := of("home"); now.SHA256 != home.SHA256 || now.ReadChats[0] != "user:1" {
		t.Errorf("home's access changed: %+v", now)
	}
	if now, _ := of("work"); now.SHA256 != hash {
		t.Errorf("work's access changed: %+v", now)
	}

	w.must("access", "revoke", "claude", "--config", w.cfg, "--tenant", "work")
	if _, there := of("work"); there {
		t.Error("work's access is still there")
	}
	if now, there := of("home"); !there || now.SHA256 != home.SHA256 {
		t.Errorf("home's access: %+v", now)
	}
	if _, err := os.Stat(w.tokenFile("claude")); err != nil {
		t.Errorf("home's token file went with work's access: %v", err)
	}
	// A name that only another tenant has is not changed from here.
	if _, err := w.run("access", "add", "claude", "--config", w.cfg, "--account", "guest", "--chats", "user:7", "--replace-access"); err == nil || !strings.Contains(err.Error(), "home") {
		t.Errorf("replacing another tenant's access: %v", err)
	}
	w.must("access", "add", "claude", "--config", w.cfg, "--tenant", "home", "--account", "main", "--chats", "user:8", "--replace-access")
	if now, _ := of("home"); now.ReadChats[0] != "user:8" || now.SHA256 != home.SHA256 {
		t.Errorf("home's access after its change: %+v", now)
	}
	if _, err := w.run("access", "revoke", "claude", "--config", w.cfg, "--tenant", "work"); err == nil {
		t.Error("revoked one that is not there")
	}
	w.must("access", "revoke", "claude", "--config", w.cfg)
	if _, err := os.Stat(w.tokenFile("claude")); !os.IsNotExist(err) {
		t.Errorf("the token file is still there: %v", err)
	}
}

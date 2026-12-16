package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/private"
)

func (c *cli) hookInstall(ctx context.Context, cmd string, args []string) error {
	fs := c.flags("hook "+cmd, c.errOut)
	path := fs.String("config", "", "configuration file")
	clients := fs.String("client", "claude,codex", "claude, codex or both")
	dry := fs.Bool("dry-run", false, "show changes only")
	if done, err := parse(fs, args); done {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("expected --client claude,codex")
	}
	file, err := c.configPath(*path)
	if err != nil {
		return err
	}
	exe, err := c.executable()
	if err != nil {
		return err
	}
	remove := cmd == "uninstall"
	type change struct {
		path          string
		before, after []byte
	}
	var changes []change
	seen := map[string]bool{}
	for _, client := range strings.Split(*clients, ",") {
		if seen[client] {
			continue
		}
		seen[client] = true
		target, err := c.hookPath(client)
		if err != nil {
			return err
		}
		info, err := os.Lstat(target)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		var before []byte
		if info != nil {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%s is not a regular file", target)
			}
			before, err = os.ReadFile(target)
			if err != nil {
				return err
			}
		} else if remove {
			continue
		}
		entry, err := hookEntry(runtime.GOOS, exe, file, client)
		if err != nil {
			return err
		}
		after, err := editHookFile(before, entry, remove)
		if err != nil {
			return fmt.Errorf("%s: %w", target, err)
		}
		if !bytes.Equal(before, after) {
			changes = append(changes, change{target, before, after})
		}
	}
	if !remove {
		if err := c.installHookAccess(ctx, file, *dry); err != nil {
			return err
		}
	}
	for _, ch := range changes {
		fmt.Fprintln(c.out, cmd, ch.path)
		if *dry {
			continue
		}
		if err := private.MkdirAll(filepath.Dir(ch.path)); err != nil {
			return err
		}
		now, err := os.ReadFile(ch.path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if !bytes.Equal(now, ch.before) || (err == nil) != (ch.before != nil) {
			return fmt.Errorf("%s changed during install", ch.path)
		}
		if _, err = configfile.Backup(ch.path, c.now()); err != nil {
			return err
		}
		if err = configfile.WriteAtomic(ch.path, ch.after, 0600); err != nil {
			return err
		}
	}
	if len(changes) == 0 {
		fmt.Fprintln(c.out, "Hook files unchanged.")
	}
	if !remove && seen["codex"] {
		fmt.Fprintln(c.out, "Review and trust the new hook in Codex /hooks.")
	}
	if *dry {
		fmt.Fprintln(c.out, "Dry run, nothing written.")
	} else if !remove {
		arg := diag.ConfigArg(file, c.getenv)
		fmt.Fprintf(c.out, "Next, run these commands in order.\n  gramux hook on%s\n  gramux hook test %s%s\n", arg, strings.Split(*clients, ",")[0], arg)
	}
	return nil
}

func (c *cli) installHookAccess(ctx context.Context, file string, dry bool) error {
	doc, err := configfile.Open(file)
	if err != nil {
		return err
	}
	if !doc.Exists {
		return fmt.Errorf("no configuration at %s", file)
	}
	cfg, err := doc.Check()
	if err != nil {
		return err
	}
	if t, ok, err := doc.Token("", "hook"); err != nil {
		return err
	} else if ok {
		if !slices.Equal(t.Scopes, []string{policy.ScopeAsk}) {
			return errors.New("existing hook access needs the ask scope alone")
		}
		if state, _, _ := configfile.CheckToken(file, "hook", t.SHA256); state != configfile.TokenMatches {
			return errors.New("missing or invalid hook token file")
		}
		return nil
	}
	bots := cfg.BotsOf(cfg.OwnerBot)
	if len(bots) != 1 {
		return errors.New("configure one owner bot or create hook access with --tenant, --profile custom and --scopes ask first")
	}
	ch := &configfile.Change{Doc: doc, Now: c.now}
	for tenant, bot := range bots {
		_, err = ensureAccess(ch, access.Request{Name: "hook", Profile: access.Custom, Tenant: tenant, Accounts: []string{bot.User}, Scopes: []string{policy.ScopeAsk}}, false, false)
		if err != nil {
			return err
		}
	}
	if _, err = doc.Check(); err != nil {
		return err
	}
	fmt.Fprintln(c.out, "Create hook access with scope ask.")
	if dry {
		return nil
	}
	if _, err = ch.Commit(); err != nil {
		return err
	}
	c.takeEffect(ctx, file, cfg.Listen, anyOwner(file, cfg.Tokens))
	return nil
}

// Splice only the changed value. Decoding and marshaling the entire settings
// file would reformat unrelated client settings and lose their ordering.
func editHookFile(raw []byte, entry map[string]any, remove bool) ([]byte, error) {
	if raw == nil {
		raw = []byte("{}\n")
	}
	if !utf8.Valid(raw) {
		return nil, errors.New("invalid UTF-8")
	}
	return hookMember(raw, "hooks", remove, func(hooks []byte) ([]byte, error) {
		return hookMember(hooks, permissionEvent, remove, func(list []byte) ([]byte, error) {
			if list == nil {
				list = []byte("[]")
			}
			var groups []json.RawMessage
			if err := json.Unmarshal(list, &groups); err != nil || groups == nil {
				return nil, errors.New("PermissionRequest must be an array")
			}
			pos := 1
			for i, g := range groups {
				start := pos + bytes.Index(list[pos:], g)
				var group map[string]any
				if err := json.Unmarshal(g, &group); err != nil || group == nil {
					return nil, errors.New("invalid permission group")
				}
				if reflect.DeepEqual(group, entry) {
					if !remove {
						return list, nil
					}
					end := start + len(g)
					if i > 0 {
						start = pos
					} else if len(groups) > 1 {
						end += bytes.IndexByte(list[end:], ',') + 1
					}
					return slices.Concat(list[:start], list[end:]), nil
				}
				pos = start + len(g)
			}
			if remove {
				return list, nil
			}
			add, err := json.Marshal(entry)
			if err != nil {
				return nil, err
			}
			if len(groups) > 0 {
				add = append([]byte(","), add...)
			}
			return slices.Concat(list[:pos], add, list[pos:]), nil
		})
	})
}

func hookMember(raw []byte, key string, remove bool, edit func([]byte) ([]byte, error)) ([]byte, error) {
	if raw == nil {
		raw = []byte("{}")
	}
	obj, err := configfile.ParseObject(raw)
	if err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	_, _ = d.Token()
	for d.More() {
		k, _ := d.Token()
		var value json.RawMessage
		if err = d.Decode(&value); err != nil {
			return nil, err
		}
		if k == key {
			end := int(d.InputOffset())
			changed, err := edit(value)
			if err != nil {
				return nil, err
			}
			return slices.Concat(raw[:end-len(value)], changed, raw[end:]), nil
		}
	}
	if remove {
		return raw, nil
	}
	value, err := edit(nil)
	if err != nil {
		return nil, err
	}
	prefix := fmt.Sprintf("%q:", key)
	if len(obj.Keys()) > 0 {
		prefix = "," + prefix
	}
	pos := int(d.InputOffset())
	return slices.Concat(raw[:pos], []byte(prefix), value, raw[pos:]), nil
}

func (c *cli) hookPath(client string) (string, error) {
	var dir, name string
	switch client {
	case "claude":
		dir, name = c.getenv("CLAUDE_CONFIG_DIR"), "settings.json"
	case "codex":
		dir, name = c.getenv("CODEX_HOME"), "hooks.json"
	default:
		return "", fmt.Errorf("unknown hook client %q", client)
	}
	if dir == "" {
		dir = filepath.Join(c.home(), "."+client)
	}
	return filepath.Join(dir, name), nil
}

// hookEntry is what the client runs. On Windows there is no shell that every
// client uses: Claude Code starts the program itself, and Codex gets a line
// that cmd.exe and PowerShell read alike.
func hookEntry(goos, exe, file, client string) (map[string]any, error) {
	hook := map[string]any{"type": "command", "timeout": float64(600), "statusMessage": "Waiting for the Gramux owner"}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	switch {
	case goos != "windows":
		hook["command"] = "exec " + quote(exe) + " hook " + client + " --config " + quote(file)
	case client == "claude":
		hook["command"] = exe
		hook["args"] = []any{"hook", client, "--config", file}
	default:
		// Codex runs it in the user's shell.
		line := exe + " hook " + client + " --config " + file
		if strings.ContainsAny(exe+file, "%$`\"“”„") {
			return nil, fmt.Errorf("Codex cannot start the hook from a path with %%, $, a quote or a backquote in it: move %s or %s", exe, file)
		}
		if strings.ContainsFunc(exe+file, func(r rune) bool { return r > '~' || strings.ContainsRune(" '&()[]{};,+~@#^!=|<>", r) }) {
			// By its full path: cmd.exe looks in the current folder first.
			line = `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe -NoProfile -NonInteractive -Command "& ` + configfile.PowerShell(exe) + " hook " + client + " --config " + configfile.PowerShell(file) + `"`
		}
		hook["command"] = line
	}
	return map[string]any{"hooks": []any{hook}}, nil
}

func (c *cli) hookSummary(file string) string {
	state, err := readHookState(file)
	status := "off"
	switch {
	case err != nil:
		status = "cannot read switch"
	case state.ID != "" && !state.Until.IsZero():
		status = "on until " + state.Until.Local().Format("2006-01-02 15:04")
	case state.ID != "":
		status = "on"
	}
	exe, err := c.executable()
	if err != nil {
		return status + " · cannot check clients"
	}
	var installed []string
	for _, name := range []string{"claude", "codex"} {
		path, _ := c.hookPath(name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			installed = append(installed, name+" (cannot check)")
			continue
		}
		raw, err := os.ReadFile(path)
		entry, entryErr := hookEntry(runtime.GOOS, exe, file, name)
		without, parseErr := editHookFile(raw, entry, true)
		if err != nil || entryErr != nil || parseErr != nil {
			installed = append(installed, name+" (cannot check)")
			continue
		}
		if !bytes.Equal(raw, without) {
			installed = append(installed, name)
		}
	}
	if len(installed) == 0 {
		return status + " · no clients installed"
	}
	status += " · " + strings.Join(installed, ", ")
	if slices.Contains(installed, "codex") {
		status += " · check trust in Codex /hooks"
	}
	return status
}

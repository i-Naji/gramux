package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// systemdManager is a user unit in ~/.config/systemd/user, driven by
// systemctl --user. Without `loginctl enable-linger` it runs only while the user
// has a session, so the documentation names that step. unit is set in tests.
type systemdManager struct{ unit string }

func (m systemdManager) name() string { return or(m.unit, serviceName) + ".service" }

func (m systemdManager) path() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(base) {
		base = filepath.Join(homeDir(), ".config")
	}
	return filepath.Join(base, "systemd", "user", m.name()), nil
}

func (systemdManager) render(p servicePlan) []byte { return renderSystemd(p) }

func (systemdManager) names(config string) string { return `"--config" ` + systemdQuote(config) }

func (systemdManager) systemctl(ctx context.Context, c *cli, args ...string) (string, error) {
	path, err := c.runner.LookPath("systemctl")
	if err != nil {
		return "", fmt.Errorf("systemctl not found: %w", err)
	}
	return c.runService(ctx, path, append([]string{"--user"}, args...)...)
}

// show is a property of the unit as systemd knows it.
func (m systemdManager) show(ctx context.Context, c *cli, property string) (string, error) {
	out, err := m.systemctl(ctx, c, "show", "--property="+property, "--value", m.name())
	return strings.TrimSpace(out), err
}

func (m systemdManager) running(ctx context.Context, c *cli) bool {
	_, err := m.systemctl(ctx, c, "is-active", "--quiet", m.name())
	return err == nil
}

func (m systemdManager) conflict(ctx context.Context, c *cli) error {
	from, err := m.show(ctx, c, "FragmentPath")
	if err != nil {
		return fmt.Errorf("ask systemd about %s: %w", m.name(), err)
	}
	unit, err := m.path()
	if err != nil || from == "" || from == unit || sameFile(from, unit) {
		return err
	}
	return fmt.Errorf("systemd has another unit called %s, at %s; remove or rename that one first", m.name(), from)
}

// load names the unit by its file, which systemd then links if it does not look
// in that folder itself.
func (m systemdManager) load(ctx context.Context, c *cli, file string) error {
	if _, err := m.systemctl(ctx, c, "daemon-reload"); err != nil {
		return err
	}
	m.allowStart(ctx, c)
	_, err := m.systemctl(ctx, c, "enable", "--now", file)
	return err
}

// allowStart clears systemd's count of starts. It refuses the sixth in ten
// seconds, which is meant for a program that keeps failing, not for a person who
// removes a few accounts in a row.
func (m systemdManager) allowStart(ctx context.Context, c *cli) {
	_, _ = m.systemctl(ctx, c, "reset-failed", m.name()) // an error says that there is no such unit yet
}

func (m systemdManager) unload(ctx context.Context, c *cli) error {
	state, err := m.show(ctx, c, "LoadState")
	if err != nil {
		return err
	}
	if state == "not-found" {
		return nil
	}
	if _, err := m.systemctl(ctx, c, "stop", m.name()); err != nil {
		return err
	}
	unit, err := m.path()
	if err != nil {
		return err
	}
	if _, err := os.Stat(unit); errors.Is(err, os.ErrNotExist) {
		return nil // nothing to disable: its file is gone
	}
	_, err = m.systemctl(ctx, c, "disable", m.name())
	return err
}

func (m systemdManager) forget(ctx context.Context, c *cli) error {
	_, err := m.systemctl(ctx, c, "daemon-reload")
	return err
}

func (m systemdManager) control(ctx context.Context, c *cli, action string) error {
	switch action {
	case "status":
		out, err := m.systemctl(ctx, c, "status", m.name(), "--no-pager")
		fmt.Fprint(c.out, out)
		if err != nil && out != "" {
			return errQuiet // it says itself that the unit does not run
		}
		return err
	case "start", "stop", "restart":
		if action != "stop" {
			m.allowStart(ctx, c)
		}
		_, err := m.systemctl(ctx, c, action, m.name())
		return err
	}
	return fmt.Errorf("unknown action %q", action)
}

func (systemdManager) logPath() string { return "" } // the journal, not a file

func (m systemdManager) logHint() string {
	return "journalctl --user -u " + strings.TrimSuffix(m.name(), ".service")
}

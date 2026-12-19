package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// launchdManager is a LaunchAgent in ~/Library/LaunchAgents, driven by launchctl.
// Its commands are untagged so the rendering and paths compile everywhere; only
// serviceManager picks it on macOS. label and home are set in tests.
type launchdManager struct{ label, home string }

const launchctl = "/bin/launchctl"

func (m launchdManager) name() string { return or(m.label, serviceName) }

func (m launchdManager) library() string { return filepath.Join(or(m.home, homeDir()), "Library") }

// domain is the per-user launchd domain of the logged-in user.
func (launchdManager) domain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

func (m launchdManager) path() (string, error) {
	return filepath.Join(m.library(), "LaunchAgents", m.name()+".plist"), nil
}

func (m launchdManager) render(p servicePlan) []byte { return renderLaunchd(m.name(), p) }

func (launchdManager) names(config string) string { return "<string>" + xmlText(config) + "</string>" }

func (m launchdManager) target() string { return m.domain() + "/" + m.name() }

func (m launchdManager) running(ctx context.Context, c *cli) bool {
	_, err := c.runService(ctx, launchctl, "print", m.target())
	return err == nil
}

func (m launchdManager) conflict(ctx context.Context, c *cli) error {
	out, err := c.runService(ctx, launchctl, "print", m.target())
	if err != nil {
		return nil // nothing has the name
	}
	unit, err := m.path()
	if err != nil {
		return err
	}
	for line := range strings.Lines(out) {
		if from, ok := strings.CutPrefix(strings.TrimSpace(line), "path = "); ok {
			if from != unit && !sameFile(from, unit) {
				return fmt.Errorf("launchd runs another service called %s, from %s; unload that one first", m.name(), from)
			}
			return nil
		}
	}
	return nil
}

func (m launchdManager) load(ctx context.Context, c *cli, file string) error {
	_, err := c.runService(ctx, launchctl, "bootstrap", m.domain(), file)
	return err
}

// launchdStop is a little more than ExitTimeOut, after which launchd kills it.
const launchdStop = 25 * time.Second

// unload stops the service and waits until it is gone. bootout returns while
// the process still ends, and until then the name and the address are taken.
func (m launchdManager) unload(ctx context.Context, c *cli) error {
	if !m.running(ctx, c) {
		return ctx.Err()
	}
	_, err := c.runService(ctx, launchctl, "bootout", m.target())
	ctx, cancel := context.WithTimeout(ctx, launchdStop)
	defer cancel()
	for m.running(ctx, c) {
		select {
		case <-ctx.Done():
			return errors.Join(err, fmt.Errorf("%s did not stop in time", m.name()))
		case <-time.After(200 * time.Millisecond):
		}
	}
	// A cancelled command looks like a service that is not there.
	return ctx.Err()
}

func (launchdManager) forget(context.Context, *cli) error { return nil }

func (m launchdManager) control(ctx context.Context, c *cli, action string) error {
	file, err := m.path()
	if err != nil {
		return err
	}
	switch action {
	case "status":
		out, err := c.runService(ctx, launchctl, "print", m.target())
		if err != nil {
			how := "install it with gramux service install"
			if _, err := os.Stat(file); err == nil {
				how = "start it with gramux service start"
			}
			fmt.Fprintf(c.out, "%s is not running (%s)\n", m.name(), how)
			return errQuiet
		}
		fmt.Fprint(c.out, out)
		return nil
	case "start", "restart":
		if !m.running(ctx, c) {
			if _, err := os.Stat(file); err != nil {
				return errors.New("not installed; run gramux service install")
			}
			return m.load(ctx, c, file)
		}
		args := []string{"kickstart", m.target()}
		if action == "restart" {
			args = []string{"kickstart", "-k", m.target()}
		}
		_, err := c.runService(ctx, launchctl, args...)
		return err
	case "stop":
		// bootout stops it and unloads it; it starts again at the next login or
		// with service start. A stopped service never comes back by itself.
		return m.unload(ctx, c)
	}
	return fmt.Errorf("unknown action %q", action)
}

func (m launchdManager) logPath() string {
	return filepath.Join(m.library(), "Logs", m.name()+".log")
}

func (m launchdManager) logHint() string { return m.logPath() }

package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/configfile"
)

func TestSetupRerunReusesWithoutRewriting(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--listen", "127.0.0.1:0", "--fixture", "--non-interactive", "--config", w.cfg)
	before := fileText(t, w.cfg)
	tok := fileText(t, w.tokenFile("agent"))
	fi, _ := os.Stat(w.cfg)

	out := w.must("setup", "--listen", "127.0.0.1:0", "--fixture", "--non-interactive", "--config", w.cfg)
	contains(t, out, "agent (unchanged)", "is already as planned")
	if fileText(t, w.cfg) != before || fileText(t, w.tokenFile("agent")) != tok {
		t.Error("a no-op rerun changed files")
	}
	if fi2, _ := os.Stat(w.cfg); !fi2.ModTime().Equal(fi.ModTime()) {
		t.Error("a no-op rerun rewrote the configuration")
	}
	if b := backups(t, w.cfg); len(b) != 0 {
		t.Errorf("backups after a no-op: %v", b)
	}
}

func TestSetupNeverBroadensOrRotatesWithoutBeingAsked(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--listen", "127.0.0.1:0", "--fixture", "--non-interactive", "--config", w.cfg)
	before := fileText(t, w.cfg)
	tok := fileText(t, w.tokenFile("agent"))

	out, err := w.run("setup", "--non-interactive", "--config", w.cfg, "--chats", "user:501,user:502")
	if err == nil || !strings.Contains(err.Error(), "--replace-access") {
		t.Fatalf("broadening without --replace-access: %v\n%s", err, out)
	}
	if fileText(t, w.cfg) != before {
		t.Fatal("refused change wrote the configuration")
	}

	out = w.must("setup", "--listen", "127.0.0.1:0", "--non-interactive", "--config", w.cfg, "--chats", "user:501,user:502", "--replace-access")
	contains(t, out, "agent (updated)")
	if got := w.token("agent").ReadChats; !slices.Equal(got, []string{"user:501", "user:502"}) {
		t.Errorf("read chats %v", got)
	}
	if fileText(t, w.tokenFile("agent")) != tok {
		t.Error("changing permissions rotated the token")
	}
	b := backups(t, w.cfg)
	if len(b) != 1 || fileText(t, b[0]) != before || mode(t, b[0]) != 0o600 {
		t.Errorf("backup %v", b)
	}

	// A lost token file is not silently replaced.
	os.Remove(w.tokenFile("agent"))
	if _, err := w.run("setup", "--non-interactive", "--config", w.cfg, "--chats", "user:501,user:502"); err == nil || !strings.Contains(err.Error(), "--rotate") {
		t.Fatalf("missing token without --rotate: %v", err)
	}
	old := w.token("agent").SHA256
	w.must("setup", "--listen", "127.0.0.1:0", "--non-interactive", "--config", w.cfg, "--chats", "user:501,user:502", "--rotate")
	if w.token("agent").SHA256 == old {
		t.Error("rotate kept the hash")
	}
	if configfile.Quote(w.tokenFile("agent")) == "" || mode(t, w.tokenFile("agent")) != 0o600 {
		t.Error("rotated token file")
	}
}

func TestSetupRejectsIncompleteFlagsWithoutWriting(t *testing.T) {
	cases := [][]string{
		{"setup", "--non-interactive"},                                        // which engine
		{"setup", "--non-interactive", "--fixture", "--live"},                 // both
		{"setup", "--non-interactive", "--live"},                              // no account
		{"setup", "--non-interactive", "--live", "--account", "main"},         // no way to authorize
		{"setup", "--non-interactive", "--live", "--account", "main", "--qr"}, // no chats for a live account
		{"setup", "--non-interactive", "--fixture", "--profile", "reply"},     // no recipients
		{"setup", "--non-interactive", "--fixture", "--profile", "research"},  // no sources
		{"setup", "--non-interactive", "--fixture", "--profile", "custom", "--scopes", "accounts"},
		{"setup", "--non-interactive", "--fixture", "--chats", "*"}, // * needs --all-chats
		{"setup", "--non-interactive", "--fixture", "--chats", "../etc"},
		{"setup", "--non-interactive", "--fixture", "--access-name", "../evil"},
		{"setup", "--non-interactive", "--fixture", "--client", "vim"},
		{"setup", "--non-interactive", "--fixture", "--skill"}, // where
		{"setup", "--non-interactive", "--live", "--account", "main", "--tdata", "/nonexistent/tdata", "--chats", "user:1"},
	}
	for _, args := range cases {
		w := newWorld(t)
		out, err := w.run(append(args, "--config", w.cfg)...)
		if err == nil {
			t.Errorf("%v succeeded:\n%s", args, out)
		}
		if _, serr := os.Stat(w.cfg); !errors.Is(serr, fs.ErrNotExist) {
			t.Errorf("%v wrote a configuration", args)
		}
		if _, serr := os.Stat(configfile.TokenDir(w.cfg)); !errors.Is(serr, fs.ErrNotExist) {
			t.Errorf("%v wrote tokens", args)
		}
	}
}

func TestSetupInteractiveFixture(t *testing.T) {
	w := newWorld(t)
	input := strings.Join([]string{
		"2",    // sample chats
		"1",    // read-only
		"",     // chats: user:501
		"n",    // no downloads
		"none", // no clients
		"y",    // write
		"n",    // do not start
	}, "\n") + "\n"
	c, out := w.cli(input, true)
	if err := c.run(context.Background(), []string{"setup", "--listen", "127.0.0.1:0", "--config", w.cfg}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	contains(t, out.String(), "What may the agent do?", "chat names and unread counts", "Write these changes", "Next steps")
	if got := w.token("agent").ReadChats; !slices.Equal(got, []string{"user:501"}) {
		t.Errorf("chats %v", got)
	}
}

func TestSetupInteractiveCancelAndInvalidAnswersWriteNothing(t *testing.T) {
	for name, input := range map[string]string{
		"eof":                "1\n",
		"invalid":            "7\nx\n0\n",
		"declined":           "2\n1\n\nn\nnone\nn\n",
		"every chat refused": "2\n1\n*\nn\n",
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			c, out := w.cli(input, true)
			err := c.run(context.Background(), []string{"setup", "--listen", "127.0.0.1:0", "--config", w.cfg})
			if err == nil {
				t.Fatalf("setup succeeded:\n%s", out)
			}
			if _, serr := os.Stat(w.cfg); !errors.Is(serr, fs.ErrNotExist) {
				t.Error("wrote a configuration")
			}
		})
	}
}

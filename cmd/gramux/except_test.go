package main

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestEveryChatExceptSomeFromTheCommandLine(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--chats", "me", "--listen", freeAddr(t))
	at := func(args ...string) []string { return append(args, "--config", w.cfg) }

	out := w.must(at("access", "add", "helper", "--account", "U1", "--profile", "reply", "--all-chats", "--send-to-all", "--except", "user:1,@Bob_1", "--send-except", "user:3")...)
	contains(t, out, "reads every chat except user:1, @Bob_1", "sends to every chat except user:1, @Bob_1, user:3", "login codes", "--approve send")
	tok := w.token("helper")
	if !slices.Equal(tok.ReadChats, []string{"*"}) || !slices.Equal(tok.SendTo, []string{"*"}) || !slices.Equal(tok.ReadExcept, []string{"user:1", "@Bob_1"}) {
		t.Fatalf("%+v", tok)
	}
	// ungrant takes a chat out of every chat, and grant puts it back.
	contains(t, w.must(at("access", "ungrant", "helper", "--chats", "user:9", "--send-to", "user:9")...), "reads every chat except user:1, @Bob_1, user:9")
	contains(t, w.must(at("access", "grant", "helper", "--chats", "user:9,@bob_1")...), "after:  read and reply; reads every chat except user:1; sends to every chat except user:1, @Bob_1, user:3, user:9")
	contains(t, w.must(at("access", "grant", "helper", "--except", "user:777000")...), "reads every chat except user:1, user:777000")

	// Every chat is never one star among other words.
	for _, args := range [][]string{
		{"access", "add", "x", "--account", "U1", "--chats", "*"}, {"access", "add", "x", "--account", "U1", "--profile", "reply", "--chats", "me", "--send-to", "*"},
		{"access", "grant", "helper", "--chats", "*"}, {"access", "grant", "helper", "--send-to", "*"},
		{"access", "add", "x", "--account", "U1", "--chats", "me", "--all-chats"},
		{"access", "add", "x", "--account", "U1", "--profile", "custom", "--scopes", "chats", "--except", "user:1"},
	} {
		if out, err := w.run(at(args...)...); err == nil {
			t.Errorf("%v passed:\n%s", args, out)
		}
	}
	w.must(at("access", "add", "named", "--account", "U1", "--chats", "user:1")...)
	contains(t, w.must(at("access", "ungrant", "named", "--chats", "user:7")...), "Not on its lists: user:7", "Nothing changes")
	contains(t, w.must(at("access", "grant", "named", "--all-chats", "--except", "user:5")...), "reads every chat except user:5")
}

func TestSetupAsksForTheExceptionsToEveryChat(t *testing.T) {
	w := newWorld(t)
	w.fakeClient("codex")
	// Reads *, sure, but not user:1; sends to *, sure, and the same exception.
	c, out := w.cli("*\ny\nuser:1\n*\ny\n\ny\nn\n", true)
	err := c.run(t.Context(), []string{"setup", "--listen", "127.0.0.1:0", "--config", w.cfg, "--fixture", "--account", "U1", "--profile", "reply", "--client", "codex", "--skill"})
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	tok := w.token("codex")
	if !slices.Equal(tok.ReadChats, []string{"*"}) || !slices.Equal(tok.SendTo, []string{"*"}) || !slices.Equal(tok.ReadExcept, []string{"user:1"}) || !slices.Equal(tok.SendExcept, []string{"user:1"}) {
		t.Fatalf("%+v\n%s", tok, out)
	}
	// Telegram's own chat is the exception offered.
	contains(t, out.String(), "Chats it must never read", "["+telegramService+"]")
}

// An ungrant that the service missed takes effect when it is given again.
func TestTheSameUngrantAgainReachesTheService(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t))
	w.must("access", "add", "helper", "--account", "U1", "--chats", "user:1,user:2", "--config", w.cfg)
	w.daemon(t)
	args := []string{"access", "ungrant", "helper", "--chats", "user:1", "--config", w.cfg}

	owner := w.tokenFile("owner")
	raw, err := os.ReadFile(owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(owner); err != nil {
		t.Fatal(err)
	}
	if out, err := w.run(args...); err == nil || !strings.Contains(out, "still uses the old permissions") {
		t.Fatalf("an ungrant that did not reach the service: %v\n%s", err, out)
	}
	if err := os.WriteFile(owner, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	contains(t, w.must(args...), "Nothing changes in the configuration", "takes effect now")
}

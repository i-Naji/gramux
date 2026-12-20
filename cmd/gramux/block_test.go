package main

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/config"
)

func TestAnAccessIsChangedOneThingAtATime(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--chats", "me", "--listen", freeAddr(t))
	w.must("access", "add", "helper", "--account", "U1", "--chats", "user:1", "--expires", "7d", "--config", w.cfg)
	ends := w.token("helper").ExpiresAt
	for _, step := range []struct {
		say  string // after "gramux access"
		want []string
		tok  func(config.Token) bool
	}{
		{"allow helper read user:2 @Bob_1", []string{"now:    read-only; reads user:1, user:2, @Bob_1"}, nil},
		{"allow helper send me", []string{"read and reply", "sends to me"}, nil},
		{"allow helper files", []string{"files"}, func(t config.Token) bool { return slices.Contains(t.Scopes, "files") }},
		{"remove helper files", nil, func(t config.Token) bool { return !slices.Contains(t.Scopes, "files") }},
		{"remove helper read @bob_1", []string{"now:    read and reply; reads user:1, user:2;"}, nil},
		{"remove helper read user:7", []string{"Not on its read list: user:7", "Nothing changes"}, nil},
		// A block is saved before there is anything to block.
		{"block helper user:9,@Boss_1", []string{"never reads user:9, @Boss_1", "never sends to user:9, @Boss_1"}, nil},
		{"allow helper read all", []string{"reads every chat; never reads user:9, @Boss_1", "login codes arrive there"}, func(t config.Token) bool { return slices.Equal(t.ReadChats, []string{"user:1", "user:2", "*"}) }},
		{"allow helper send all", []string{"--approve send"}, nil},
		{"remove helper read user:5", []string{"It may still read user:5 through all", "gramux access block helper read user:5"}, func(t config.Token) bool { return len(t.ReadBlocks) == 2 }},
		{"block helper read user:5", []string{"never reads user:9, @Boss_1, user:5"}, func(t config.Token) bool { return len(t.SendBlocks) == 2 }},
		{"unblock helper user:5", []string{"It may read user:5 again", "Not blocked to send: user:5"}, nil},
		{"remove helper read all", []string{"It may still read what you named: user:1, user:2"}, func(t config.Token) bool { return slices.Equal(t.ReadChats, []string{"user:1", "user:2"}) }},
		{"unblock helper read user:9", []string{"Nothing else lets it read user:9", "gramux access allow helper read user:9"}, nil},
		{"block helper read @Carol_1", []string{"If an ID and a @name are the same chat"}, nil},
	} {
		out := w.must(append(append([]string{"access"}, strings.Fields(step.say)...), "--config", w.cfg)...)
		contains(t, out, step.want...)
		if step.tok != nil && !step.tok(w.token("helper")) {
			t.Fatalf("%s: %+v", step.say, w.token("helper"))
		}
	}
	if w.token("helper").ExpiresAt != ends {
		t.Error("the changes moved the end of the access")
	}

	was := w.token("helper")
	for say, want := range map[string]string{
		"allow helper user:1":        "say read or send",
		"allow helper":               "write it as",
		"allow helper read":          "write it as",
		"allow helper read *":        "write all",
		"block helper all":           "a block names chats",
		"allow helper files user:1":  "no chat goes with them",
		"allow helper read send me":  "one of read, send and files",
		"allow helper read @boss_1":  "gramux access unblock helper read @boss_1",
		"allow helper read nonsense": "not a chat id",
		"allow nobody read me":       "no access called nobody",
		"allow":                      "needs the NAME",
		"allow owner read me":        "owner's access",
		"grant helper --chats me":    "unknown",
	} {
		if out, err := w.run(append(append([]string{"access"}, strings.Fields(say)...), "--config", w.cfg)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v\n%s", say, err, out)
		}
	}
	contains(t, w.must("access", "block", "--config", w.cfg, "--dry-run", "helper", "folder:My Private Things"), "folder:My Private Things", "Dry run")
	if now := w.token("helper"); !slices.Equal(now.ReadBlocks, was.ReadBlocks) || !slices.Equal(now.ReadChats, was.ReadChats) {
		t.Errorf("a refused or dry change was written: %+v", now)
	}
}

func TestBlocksFromAccessAdd(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--chats", "me", "--listen", freeAddr(t))
	at := func(args ...string) []string { return append(args, "--config", w.cfg) }
	out := w.must(at("access", "add", "helper", "--account", "U1", "--profile", "reply", "--all-chats", "--send-to-all", "--block", "user:1,@Bob_1", "--block-send", "user:3")...)
	contains(t, out, "reads every chat; never reads user:1, @Bob_1; sends to every chat; never sends to user:1, @Bob_1, user:3", "login codes arrive there", "--approve send")
	// A block also stands on an access that sends nowhere.
	w.must(at("access", "add", "reader", "--account", "U1", "--chats", "me", "--block", "user:1")...)
	if tok := w.token("reader"); !slices.Equal(tok.SendBlocks, []string{"user:1"}) {
		t.Errorf("%+v", tok)
	}
	// Setting all of an access anew says which blocks are gone.
	contains(t, w.must(at("access", "add", "helper", "--account", "U1", "--all-chats", "--block", "@bob_1", "--replace-access")...), "No longer blocked to read: user:1.", "No longer blocked to send: user:1, user:3.")
	// Every chat is never one star among other words.
	for _, args := range [][]string{
		{"access", "add", "x", "--account", "U1", "--chats", "*"}, {"access", "add", "x", "--account", "U1", "--profile", "reply", "--chats", "me", "--send-to", "*"},
		{"access", "add", "x", "--account", "U1", "--chats", "me", "--all-chats"},
		{"access", "add", "x", "--account", "U1", "--chats", "me", "--block", "*"}, {"access", "add", "x", "--account", "U1", "--chats", "user:1", "--block", "user:1"},
	} {
		if out, err := w.run(at(args...)...); err == nil {
			t.Errorf("%v passed:\n%s", args, out)
		}
	}
}

func TestSetupAsksWhatToBlock(t *testing.T) {
	w := newWorld(t)
	w.fakeClient("codex")
	// Reads *, sure, but not user:1; sends to *, sure, and the same block.
	c, out := w.cli("*\ny\nuser:1\n*\ny\n\ny\nn\n", true)
	err := c.run(t.Context(), []string{"setup", "--listen", "127.0.0.1:0", "--config", w.cfg, "--fixture", "--account", "U1", "--profile", "reply", "--client", "codex", "--skill"})
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	tok := w.token("codex")
	if !slices.Equal(tok.ReadChats, []string{"*"}) || !slices.Equal(tok.SendTo, []string{"*"}) || !slices.Equal(tok.ReadBlocks, []string{"user:1"}) || !slices.Equal(tok.SendBlocks, []string{"user:1"}) {
		t.Fatalf("%+v\n%s", tok, out)
	}
	contains(t, out.String(), "Chats to block for reading")
}

func TestAnAccessIsRenewed(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--chats", "me", "--listen", freeAddr(t))
	w.must("access", "add", "helper", "--account", "U1", "--chats", "user:1", "--expires", "2099-01-01T00:00:00Z", "--config", w.cfg)
	// The span is added to the end there is, not to today.
	w.must("access", "renew", "helper", "30d", "--config", w.cfg)
	if got := w.token("helper").ExpiresAt; got != "2099-01-31T00:00:00Z" {
		t.Errorf("ends %s", got)
	}
	w.must("access", "add", "forever", "--account", "U1", "--chats", "user:1", "--config", w.cfg)
	for _, args := range [][]string{{"forever", "30d"}, {"owner", "30d"}, {"helper"}, {"helper", "soon"}, {"helper", "2030-01-01T00:00:00Z"}} {
		if out, err := w.run(append(append([]string{"access", "renew"}, args...), "--config", w.cfg)...); err == nil {
			t.Errorf("renew %v passed:\n%s", args, out)
		}
	}
	// One that has ended counts from now.
	raw, err := os.ReadFile(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.cfg, []byte(strings.Replace(string(raw), "2099-01-31T00:00:00Z", "2020-01-31T00:00:00Z", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	ended := time.Date(2020, 1, 31, 0, 0, 0, 0, time.UTC).Local().Format("2006-01-02 15:04")
	contains(t, w.must("access", "list", "--config", w.cfg), "ended "+ended)
	contains(t, w.must("access", "renew", "helper", "24h", "--config", w.cfg), "It had ended", "works again")
	at, err := time.Parse(time.RFC3339, w.token("helper").ExpiresAt)
	if err != nil || time.Until(at) < 0 {
		t.Errorf("ends %v: %v", at, err)
	}
}

// A change that the service missed takes effect when it is given again, and
// access show tells the difference meanwhile.
func TestTheSameChangeAgainReachesTheService(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t))
	w.must("access", "add", "helper", "--account", "U1", "--chats", "user:1,user:2", "--config", w.cfg)
	show := func() string { return w.must("access", "show", "helper", "--config", w.cfg) }
	contains(t, show(), "reads", "user:1, user:2", "sends to", "no chat", "not running")
	w.daemon(t)
	contains(t, show(), "uses this form now")
	args := []string{"access", "block", "helper", "user:1", "--config", w.cfg}

	owner := w.tokenFile("owner")
	raw, err := os.ReadFile(owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(owner); err != nil {
		t.Fatal(err)
	}
	if out, err := w.run(args...); err == nil || !strings.Contains(out, "still uses the old permissions") {
		t.Fatalf("a block that did not reach the service: %v\n%s", err, out)
	}
	contains(t, show(), "does not say")
	if err := os.WriteFile(owner, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	contains(t, show(), "still uses an older form")
	contains(t, w.must(args...), "Nothing changes in the configuration", "takes effect now")
	contains(t, show(), "blocked to read", "uses this form now")
	contains(t, w.must("access", "list", "--config", w.cfg), "NAME", "2 named, 1 blocked", "connects accounts", "access show NAME")
}

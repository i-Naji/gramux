package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/testkit"
)

// A request to join whose answer was lost is let go by the owner, also while
// the service runs, and for the one channel that was meant.
func TestJoinResetLetsAChannelBeAskedAgain(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--fixture", "--non-interactive", "--config", w.cfg, "--listen", freePort(t))
	database := w.load().Database
	if err := os.MkdirAll(filepath.Dir(database), 0o700); err != nil {
		t.Fatal(err)
	}
	db := testkit.DBAt(t, database)
	store := state.New(db)
	for _, p := range []state.Peer{{Name: "@a_channel", Ref: "@a_channel", ChannelID: 7, Join: state.JoinUncertain}, {Name: "+AbCdEfGhIjKlMnOp", Ref: "+AbCdEfGhIjKlMnOp", ChannelID: 7},
		{Name: "+other", Ref: "+other", Join: state.JoinRequested}, {Name: "@mine", Ref: "@mine", ChannelID: 8, Join: state.JoinMember}} {
		if err := store.SavePeer(t.Context(), 501, p); err != nil {
			t.Fatal(err)
		}
	}
	join := func(name string) string {
		t.Helper()
		p, _, err := store.Peer(t.Context(), 501, name)
		if err != nil {
			t.Fatal(err)
		}
		return p.Join
	}
	// Who the account is was never on record: nothing can be meant.
	if out, err := w.run("join", "reset", "@a_channel", "--account", "U1", "--config", w.cfg); err == nil {
		t.Errorf("an account that never connected: %s", out)
	}
	if _, err := db.Exec(`INSERT INTO account_identity VALUES ('T1', 'U1', 501, 'user', 1)`); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"join"}, {"join", "reset", "--account", "U1"}, {"join", "reset", "@a_channel"}, {"join", "reset", "@a_channel", "--account", "U9"},
		{"join", "reset", "@unknown_one", "--account", "U1"}, {"join", "reset", "not a channel", "--account", "U1"}, {"join", "reset", "@mine", "--account", "U1"}} {
		if len(args) > 1 {
			args = append(args, "--config", w.cfg)
		}
		if out, err := w.run(args...); err == nil {
			t.Errorf("%v: %s", args, out)
		}
	}
	if join("@a_channel") != state.JoinUncertain || join("@mine") != state.JoinMember {
		t.Error("a refused command changed something")
	}
	// By any of its names, written as a person would.
	contains(t, w.must("join", "reset", "https://t.me/+AbCdEfGhIjKlMnOp", "--account", "U1", "--tenant", "T1", "--config", w.cfg), "+AbCdEfGhIjKlMnOp")
	if join("@a_channel") != state.JoinNone || join("+other") != state.JoinRequested {
		t.Errorf("after the reset: %q, the other %q", join("@a_channel"), join("+other"))
	}
	if help, err := w.run("help", "join"); err != nil || !strings.Contains(help, "reset") {
		t.Errorf("help: %s %v", help, err)
	}
}

func TestAnActionIsForgottenOnlyWhenItsEndIsUnknown(t *testing.T) {
	path, _ := writeConfig(t, config.EngineFixture)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.Open(cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	for id, state := range map[string]string{"lost": "uncertain", "sent": "done"} {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO bot_action (id, tenant, account, caller, idem_key, kind, bot, request_hash, random_id, state, created_at, attempted_at)
			VALUES (?1, 'T1', 'U1', 'helper', 'key-' || ?1, 'message', 'user:5', 'h', 1, ?2, 1, 1)`, id, state); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	run := func(args ...string) (string, error) {
		var out strings.Builder
		err := run(t.Context(), append(args, "--config", path), &out, func(string) string { return "" })
		return out.String(), err
	}
	if out, err := run("action", "list"); err != nil || !strings.Contains(out, "lost") || strings.Contains(out, "sent ") {
		t.Errorf("list: %q %v", out, err)
	}
	if out, err := run("action", "forget", "sent"); err == nil {
		t.Errorf("one that is done: %q", out)
	}
	if out, err := run("action", "forget", "lost"); err != nil || !strings.Contains(out, "user:5") || !strings.Contains(out, `"key-lost" is new again`) {
		t.Errorf("forget: %q %v", out, err)
	}
	if out, err := run("action", "list"); err != nil || strings.Contains(out, "lost") {
		t.Errorf("afterwards: %q %v", out, err)
	}
}

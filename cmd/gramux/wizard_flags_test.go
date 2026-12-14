package main

import (
	"os"
	"slices"
	"testing"

	"github.com/i-Naji/gramux/internal/configfile"
)

func TestWizardUsesSuppliedChoices(t *testing.T) {
	w := newWorld(t)
	w.fakeClient("codex")
	c, out := w.cli("y\nn\n", true)
	err := c.run(t.Context(), []string{"setup", "--listen", "127.0.0.1:0", "--config", w.cfg, "--fixture", "--account", "U1", "--profile", "reply", "--chats", "user:501", "--send-to", "user:501", "--client", "codex", "--skill"})
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if tok := w.token("codex"); !slices.Equal(tok.SendTo, []string{"user:501"}) {
		t.Fatal("wrong recipient")
	}
}

func TestAddingAccountPreservesMixedOwnerGrant(t *testing.T) {
	w := newWorld(t)
	w.must("setup", "--listen", "127.0.0.1:0", "--config", w.cfg, "--fixture")
	d, err := configfile.Open(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	tok := w.token("owner")
	tok.Scopes = append(tok.Scopes, "send")
	tok.SendTo = []string{"user:501"}
	if err := d.PutToken(tok); err != nil {
		t.Fatal(err)
	}
	if _, err := (&configfile.Change{Doc: d}).Commit(); err != nil {
		t.Fatal(err)
	}
	w.must("account", "add", "U2", "--config", w.cfg)
	if !slices.Equal(w.token("owner").Accounts, []string{"U1"}) {
		t.Fatal("silently extended sending to another account")
	}
	for _, grant := range w.load().Tokens {
		if slices.Contains(grant.Accounts, "U2") && slices.Equal(grant.Scopes, []string{"accounts"}) {
			if _, err := os.Stat(w.tokenFile(grant.Name)); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("expected separate login credential")
}

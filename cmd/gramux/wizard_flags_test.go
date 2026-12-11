package main

import (
	"github.com/i-Naji/gramux/internal/configfile"
	"os"
	"slices"
	"testing"
)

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

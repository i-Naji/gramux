package configfile

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/i-Naji/gramux/internal/config"
)

func pendingSetup(t *testing.T) (*Change, []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	raw := []byte(`{"listen":"127.0.0.1:8787","database":"store.db","accounts":[{"tenant":"T1","id":"U1"}],"engine":"fixture","tokens":[]}`)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	doc, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	c := &Change{Doc: doc}
	for _, name := range []string{"first", "second", "third"} {
		hash, _, err := c.NewToken(name, name == "first")
		if err != nil {
			t.Fatal(err)
		}
		if err := doc.PutToken(config.Token{Name: name, Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{"chats"}, SHA256: hash}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := doc.Check(); err != nil {
		t.Fatal(err)
	}
	return c, raw
}

func TestCommitPreservesNewerEdit(t *testing.T) {
	c, raw := pendingSetup(t)
	newer := bytes.Replace(raw, []byte("store.db"), []byte("new.db"), 1)
	if err := os.WriteFile(c.Doc.Path, newer, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Commit(); err == nil {
		t.Fatal("overwrote a newer edit")
	}
	if data, err := os.ReadFile(c.Doc.Path); err != nil || !bytes.Equal(data, newer) {
		t.Fatal("concurrent change lost")
	}
	for _, path := range tokenFiles(c) {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("published a credential")
		}
	}
}

func TestCommitRestoresCredentialsOnLateConflict(t *testing.T) {
	c, raw := pendingSetup(t)
	if err := os.Mkdir(TokenDir(c.Doc.Path), 0700); err != nil {
		t.Fatal(err)
	}
	paths := tokenFiles(c)
	for _, i := range []int{0, 2} {
		if err := os.WriteFile(paths[i], []byte("unchanged"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.Commit(); err == nil {
		t.Fatal("accepted a conflicting token path")
	}
	for _, i := range []int{0, 2} {
		if got, err := os.ReadFile(paths[i]); err != nil || string(got) != "unchanged" {
			t.Fatalf("token %d not restored", i)
		}
	}
	if _, err := os.Stat(paths[1]); !os.IsNotExist(err) {
		t.Fatal("orphaned token")
	}
	if data, err := os.ReadFile(c.Doc.Path); err != nil || !bytes.Equal(data, raw) {
		t.Fatal("published config despite conflict")
	}
	if err := os.Remove(paths[2]); err != nil {
		t.Fatal(err)
	}
	if res, err := c.Commit(); err != nil || !res.Wrote || res.Backup == "" {
		t.Fatalf("retry failed: %+v, %v", res, err)
	}
}

// tokenFiles are the token files the change writes.
func tokenFiles(c *Change) []string {
	var out []string
	for _, t := range c.tokens {
		out = append(out, t.path)
	}
	return out
}

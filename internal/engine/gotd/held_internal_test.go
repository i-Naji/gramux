package gotd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gotd/td/session"
)

// A connection stores its key before anyone knows who signs in with it. The
// account's file has it only once that is settled.
func TestASessionIsStoredOnlyOnceItsUserIsSettled(t *testing.T) {
	file := filepath.Join(t.TempDir(), "U1.session")
	if err := os.WriteFile(file, []byte("the old user's"), 0o600); err != nil {
		t.Fatal(err)
	}
	onDisk := func() string {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	refused := &heldSession{own: &session.FileStorage{Path: file}}
	if got, err := refused.LoadSession(ctx); err != nil || string(got) != "the old user's" {
		t.Fatalf("what is stored: %q %v", got, err)
	}
	for _, v := range []string{"another user's", ""} { // the last is what signing out stores
		if err := refused.StoreSession(ctx, []byte(v)); err != nil {
			t.Fatal(err)
		}
		if got, err := refused.LoadSession(ctx); err != nil || string(got) != v {
			t.Errorf("the connection sees %q %v, want its own %q", got, err, v)
		}
	}
	if got := onDisk(); got != "the old user's" {
		t.Errorf("a refused login left %q", got)
	}

	right := &heldSession{own: &session.FileStorage{Path: file}}
	_ = right.StoreSession(ctx, []byte("first"))
	if err := right.keep(ctx); err != nil || onDisk() != "first" {
		t.Errorf("once settled: %q %v", onDisk(), err)
	}
	if err := right.StoreSession(ctx, []byte("second")); err != nil || onDisk() != "second" {
		t.Errorf("after that: %q %v", onDisk(), err)
	}
	if got, _ := right.LoadSession(ctx); !bytes.Equal(got, []byte("second")) {
		t.Errorf("it sees %q", got)
	}

	// Nothing to store yet, and nothing there.
	fresh := &heldSession{own: &session.FileStorage{Path: filepath.Join(t.TempDir(), "none")}}
	if err := fresh.keep(ctx); err != nil {
		t.Error(err)
	}
	if _, err := fresh.LoadSession(ctx); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("no session: %v", err)
	}
}

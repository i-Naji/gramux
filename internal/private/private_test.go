package private_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/i-Naji/gramux/internal/private"
	"github.com/i-Naji/gramux/internal/private/privatetest"
)

func TestWhatIsMadeIsPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	if err := private.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	f, err := private.Temp(dir, ".x-", ".tmp")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("secret"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if raw, err := private.Read(f.Name()); err != nil || string(raw) != "secret" {
		t.Errorf("read %q, %v", raw, err)
	}
	if _, err := private.Create(f.Name()); !errors.Is(err, fs.ErrExist) {
		t.Errorf("created over a file: %v", err)
	}
	// Also what another program makes in a private folder, such as SQLite.
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := private.Check(plain); err != nil {
		t.Errorf("a file in a private folder: %v", err)
	}
	if err := private.Replace(f.Name(), plain); err != nil {
		t.Fatal(err)
	}
	if err := private.Check(plain); err != nil {
		t.Errorf("after a replace: %v", err)
	}
}

func TestASharedFileIsRefusedUntilProtected(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	privatetest.Share(t, file)
	if err := private.Check(file); !errors.Is(err, private.ErrShared) {
		t.Errorf("a shared file: %v", err)
	}
	if _, err := private.Read(file); !errors.Is(err, private.ErrShared) {
		t.Errorf("read a shared file: %v", err)
	}
	if err := private.Protect(file); err != nil {
		t.Fatal(err)
	}
	if err := private.Check(file); err != nil {
		t.Errorf("after protecting it: %v", err)
	}
	if err := private.Check(filepath.Dir(file)); !errors.Is(err, private.ErrNotRegular) {
		t.Errorf("a folder: %v", err)
	}
	if err := private.Check(file + ".none"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no file: %v", err)
	}
}

package sqlite

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestARenameReplacesNoFile(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	for name, text := range map[string]string{from: "new", to: "old"} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err := renameNew(from, to)
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skip("this system has no such rename")
	}
	if text, _ := os.ReadFile(to); !errors.Is(err, os.ErrExist) || string(text) != "old" {
		t.Errorf("over a file: %v, and it holds %q", err, text)
	}
	if err := os.Remove(to); err != nil {
		t.Fatal(err)
	}
	if err := renameNew(from, to); err != nil {
		t.Error(err)
	}
	if text, _ := os.ReadFile(to); string(text) != "new" {
		t.Errorf("it holds %q", text)
	}
}

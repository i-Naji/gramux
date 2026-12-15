// Package privatetest checks who can read a file, for tests.
package privatetest

import (
	"os"
	"testing"

	"github.com/i-Naji/gramux/internal/private"
)

// Want fails the test unless only the user can reach each file or folder.
func Want(t testing.TB, paths ...string) {
	t.Helper()
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			t.Error(err)
			continue
		}
		if err := private.Alone(f); err != nil {
			t.Errorf("%s: %v", p, err)
		}
		_ = f.Close()
	}
}

//go:build !windows

package privatetest

import (
	"os"
	"testing"
)

// Share lets every user read a file.
func Share(t testing.TB, file string) {
	t.Helper()
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
}

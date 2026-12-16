package privatetest

import (
	"os/exec"
	"testing"
)

// Share lets every user read a file. S-1-1-0 is Everyone in any language.
func Share(t testing.TB, file string) {
	t.Helper()
	if out, err := exec.Command("icacls", file, "/grant", "*S-1-1-0:R").CombinedOutput(); err != nil {
		t.Fatalf("icacls: %v\n%s", err, out)
	}
}

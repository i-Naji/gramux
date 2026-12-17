package clients

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// npm installs a client as a batch file, often below "Program Files".
func TestABatchFileGetsItsArguments(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Program Files (x)")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "client.cmd")
	if err := os.WriteFile(file, []byte("@echo off\r\necho %~1+%~2+%~3\r\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	run := System().Run
	out, errOut, code, err := run(t.Context(), file, []string{"add", `C:\my folder\gramux.exe`, "--x=y"})
	if err != nil || code != 0 || strings.TrimSpace(string(out)) != `add+C:\my folder\gramux.exe+--x=y` {
		t.Errorf("%q %q %d %v", out, errOut, code, err)
	}
	if _, _, _, err := run(t.Context(), file, []string{"a&b"}); err == nil {
		t.Error("an argument that cmd.exe would run was passed on")
	}
}

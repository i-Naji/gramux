package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The test binary stands in for gramux: it prints its arguments and input.
func TestMain(m *testing.M) {
	if os.Getenv("GRAMUX_TEST_ECHO") != "" {
		in, _ := io.ReadAll(os.Stdin)
		_, _ = os.Stdout.WriteString(strings.Join(os.Args[1:], "|") + "|" + string(in))
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestTheCodexHookRunsInEveryShell(t *testing.T) {
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{t.TempDir(), filepath.Join(t.TempDir(), "it's (my) folder")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		exe, file := filepath.Join(dir, "gramux.exe"), filepath.Join(dir, "config.json")
		if err := os.WriteFile(exe, self, 0o700); err != nil {
			t.Fatal(err)
		}
		entry, err := hookEntry("windows", exe, file, "codex")
		if err != nil {
			t.Fatal(err)
		}
		line := entry["hooks"].([]any)[0].(map[string]any)["command"].(string)
		cmd := exec.Command("cmd.exe")
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /C "` + line + `"`}
		for shell, cmd := range map[string]*exec.Cmd{"cmd": cmd, "powershell": exec.Command("powershell.exe", "-NoProfile", "-Command", line), "pwsh": exec.Command("pwsh.exe", "-NoProfile", "-Command", line)} {
			var out, errOut bytes.Buffer
			cmd.Env = append(os.Environ(), "GRAMUX_TEST_ECHO=1")
			cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader("{payload}"), &out, &errOut
			if err := cmd.Run(); err != nil {
				t.Errorf("%s: %v\n%s\n%s", shell, err, line, errOut.String())
			}
			if got, want := strings.TrimSpace(out.String()), "hook|codex|--config|"+file+"|{payload}"; got != want {
				t.Errorf("%s ran %s\n got %s\nwant %s", shell, line, got, want)
			}
		}
	}
}

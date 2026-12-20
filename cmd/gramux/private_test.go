package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/config"
)

// A session string or a passcode opens an account, so a file of one that
// others can read is refused wherever it is given.
func TestASessionFileThatOthersCanReadIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("modes do not say who can read a file here")
	}
	path, _ := writeConfig(t, config.EngineGotd)
	open := filepath.Join(t.TempDir(), "s.txt")
	if err := os.WriteFile(open, []byte(telethonString(t, 7)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"import":              {"import", "--account", "U1", "--session-file", open},
		"import passcode":     {"import", "--account", "U1", "--tdata", t.TempDir(), "--passcode-file", open},
		"account add":         {"account", "add", "x", "--session-file", open},
		"account add, passed": {"account", "add", "x", "--tdata", t.TempDir(), "--passcode-file", open},
	} {
		var out bytes.Buffer
		err := run(context.Background(), append(args, "--config", path), &out, func(string) string { return "" })
		if err == nil || !strings.Contains(err.Error(), "can be read by others; run chmod 600") {
			t.Errorf("%s: %v\n%s", name, err, out.String())
		}
	}
}

func TestAQRLoginIsNotLight(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd)
	err := run(context.Background(), []string{"account", "add", "x", "--qr", "--mode", "light", "--config", path}, &bytes.Buffer{}, func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "normal mode") {
		t.Errorf("a QR login in light mode: %v", err)
	}
}

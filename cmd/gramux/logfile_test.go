package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestALogKeepsToItsSize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "gramux.log")
	l, err := openLog(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("x", 39) + "\n"
	for range 50 {
		if n, err := l.Write([]byte(line)); err != nil || n != len(line) {
			t.Fatal(n, err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{path, path + ".1"} {
		raw := fileText(t, f)
		if len(raw) == 0 || len(raw) > 100 || strings.Trim(raw, "x\n") != "" || !strings.HasSuffix(raw, line) {
			t.Errorf("%s: %q", f, raw)
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 2 {
		t.Errorf("%d files", len(entries))
	}
	if l, err = openLog(path, 100); err != nil { // it goes on where it was
		t.Fatal(err)
	}
	defer l.Close()
	if isUnixLike() && mode(t, path).Perm() != 0o600 {
		t.Error("others can read the log")
	}
}

// What ends a background service is in its log, since nobody sees its terminal.
func TestServeLogsWhyItEnded(t *testing.T) {
	w := newWorld(t)
	log := filepath.Join(w.home, "gramux.log")
	if _, err := w.run("serve", "--config", w.cfg, "--log-file", log); err == nil {
		t.Fatal("served without a configuration")
	}
	contains(t, fileText(t, log), "gramux serve ended", "no configuration at")
}

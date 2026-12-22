package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A service or client that names the folder of one version would stop working
// when Homebrew updates Gramux and deletes that folder.
func TestAHomebrewProgramIsNamedByItsLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("there is no Homebrew here")
	}
	prefix := t.TempDir()
	write := func(parts ...string) string {
		path := filepath.Join(append([]string{prefix}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	exe := write("Cellar", "gramux", "0.1.1", "bin", "gramux")
	other := write("Cellar", "gramux", "0.1.0", "bin", "gramux")
	plain := write("tools", "bin", "gramux")
	link := filepath.Join(prefix, "bin", "gramux")
	if got := lasting(exe); got != exe {
		t.Errorf("without a link: %s", got)
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{exe: link, link: link, other: other, plain: plain} {
		if got := lasting(path); got != want {
			t.Errorf("%s is named %s, want %s", path, got, want)
		}
	}
}

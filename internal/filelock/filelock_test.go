package filelock_test

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/filelock"
)

func TestASecondHolderIsRefusedAndToldWhoHasIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.db")
	release, err := filelock.Beside(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = filelock.Beside(path)
	var held *filelock.InUse
	if !errors.As(err, &held) || !strings.Contains(err.Error(), fmt.Sprintf("in use by process %d", os.Getpid())) {
		t.Errorf("a second holder: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the lock made the file it is for: %v", err)
	}

	before, err := os.Stat(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	release()
	release() // does nothing to the next holder
	again, err := filelock.Beside(path)
	if err != nil {
		t.Fatalf("after the release: %v", err)
	}
	release()
	if _, err := filelock.Beside(path); err == nil {
		t.Error("an old release gave up a new lock")
	}
	defer again()
	// Two processes could otherwise hold locks on two files of one name.
	if after, err := os.Stat(path + ".lock"); err != nil || !os.SameFile(before, after) {
		t.Errorf("the lock file was replaced: %v", err)
	}
}

func TestEveryPathToAFileGivesOneLock(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	for link, to := range map[string]string{"folder": real, "absolute": filepath.Join(real, "service.db"), "relative": filepath.Join("real", "service.db"), "twice": "relative"} {
		if err := os.Symlink(to, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	for _, exists := range []bool{false, true} {
		if exists {
			if err := os.WriteFile(filepath.Join(real, "service.db"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		release, err := filelock.Beside(filepath.Join(real, "service.db"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"real/service.db", "real/../real/./service.db", "folder/service.db", "absolute", "relative", "twice", filepath.Join(dir, "twice")} {
			if r, err := filelock.Beside(path); err == nil {
				r()
				t.Errorf("with the file there %v: %s has a lock of its own", exists, path)
			}
		}
		release()
	}
	if _, err := filelock.Beside("none/service.db"); err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a folder that is not there: %v", err)
	}
	if err := os.Symlink("round", filepath.Join(dir, "round")); err != nil {
		t.Fatal(err)
	}
	if _, err := filelock.Beside("round"); err == nil {
		t.Error("a link to itself has a lock")
	}
}

// The kernel drops the lock of a process that was killed, and what the file
// still says about it does not matter.
func TestAKilledHolderLosesTheLock(t *testing.T) {
	if path := os.Getenv("GRAMUX_TEST_LOCK"); path != "" {
		if _, err := filelock.Beside(path); err != nil {
			t.Fatal(err)
		}
		fmt.Println("locked")
		time.Sleep(time.Minute) // until it is killed
		return
	}
	path := filepath.Join(t.TempDir(), "service.db")
	cmd := exec.Command(os.Args[0], "-test.run=^TestAKilledHolderLosesTheLock$")
	cmd.Env = append(os.Environ(), "GRAMUX_TEST_LOCK="+path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var seen []byte
	for buf := make([]byte, 512); !bytes.Contains(seen, []byte("locked")); {
		n, err := out.Read(buf)
		if seen = append(seen, buf[:n]...); err != nil {
			t.Fatalf("the holder ended early: %v\n%s", err, seen)
		}
	}
	if _, err := filelock.Beside(path); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("in use by process %d ", cmd.Process.Pid)) {
		t.Errorf("while it lives: %v, want process %d", err, cmd.Process.Pid)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	release, err := filelock.Beside(path)
	if err != nil {
		t.Fatalf("after its end: %v", err)
	}
	release()
}

// A lock file is written to, so a link in its place must not lead to some
// other file: bot locks lie in a folder that others can write to.
func TestALockFileThatIsALinkIsRefused(t *testing.T) {
	dir := t.TempDir()
	precious := filepath.Join(dir, "precious")
	if err := os.WriteFile(precious, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, make := range map[string]func(string) error{
		"a link":             func(lock string) error { return os.Symlink(precious, lock) },
		"a link to no file":  func(lock string) error { return os.Symlink(filepath.Join(dir, "none"), lock) },
		"a second hard link": func(lock string) error { return os.Link(precious, lock) },
		"a folder":           func(lock string) error { return os.Mkdir(lock, 0o700) },
	} {
		lock := filepath.Join(dir, "x.lock")
		if err := make(lock); err != nil {
			t.Fatal(err)
		}
		if release, err := filelock.Take(lock); err == nil {
			release()
			t.Errorf("%s was taken as a lock file", name)
		}
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
		if raw, _ := os.ReadFile(precious); string(raw) != "precious" {
			t.Fatalf("%s: the file it leads to now holds %q", name, raw)
		}
		if _, err := os.Stat(filepath.Join(dir, "none")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: a file was made behind it", name)
		}
	}
}

// Two hard links to a file would give two locks.
func TestAFileWithTwoNamesIsNotLocked(t *testing.T) {
	dir := t.TempDir()
	one, two := filepath.Join(dir, "one.db"), filepath.Join(dir, "two.db")
	if err := os.WriteFile(one, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(one, two); err != nil {
		t.Fatal(err)
	}
	if release, err := filelock.Beside(one); err == nil || !strings.Contains(err.Error(), "hard links") {
		t.Errorf("the lock of a file with two names: %v", err)
		if err == nil {
			release()
		}
	}
	if err := os.Remove(two); err != nil {
		t.Fatal(err)
	}
	release, err := filelock.Beside(one)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

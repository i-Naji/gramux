package recovery_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/recovery"
)

func TestAPanicIsLoggedWithItsStackAndReturnedWithoutItsValue(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	err := recovery.Do(log, "the sweep", func() error { panic("private words") })
	if !errors.Is(err, recovery.ErrPanic) || strings.Contains(err.Error(), "private") || !strings.Contains(err.Error(), "the sweep") {
		t.Errorf("error: %v", err)
	}
	for _, want := range []string{"the sweep", "private words", "recovery_test.go"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("the log lacks %q:\n%s", want, buf.String())
		}
	}
}

func TestWorkThatDoesNotPanicReturnsItsOwnError(t *testing.T) {
	own := errors.New("no disk")
	if err := recovery.Do(nil, "x", func() error { return own }); err != own {
		t.Errorf("error: %v", err)
	}
	if err := recovery.Do(nil, "x", func() error { return nil }); err != nil {
		t.Errorf("error: %v", err)
	}
}

func TestUnderWayIsTrueOnlyWhileAPanicUnwinds(t *testing.T) {
	var during, runtimeError, afterRecovery, normal bool
	_ = recovery.Do(slog.New(slog.DiscardHandler), "x", func() error {
		defer func() { during = recovery.UnderWay() }()
		panic("x")
	})
	_ = recovery.Do(slog.New(slog.DiscardHandler), "x", func() error {
		defer func() { runtimeError = recovery.UnderWay() }()
		return fmt.Errorf("%d", []int{}[len(os.Args)])
	})
	func() {
		defer func() { afterRecovery = recovery.UnderWay() }()
		defer func() { _ = recover() }()
		panic("x")
	}()
	func() { defer func() { normal = recovery.UnderWay() }() }()
	if !during || !runtimeError || afterRecovery || normal || recovery.UnderWay() {
		t.Errorf("during a panic %v and a runtime error %v; after a recovery %v, on a normal return %v", during, runtimeError, afterRecovery, normal)
	}
}

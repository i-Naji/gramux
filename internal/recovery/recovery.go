// Package recovery keeps a panic inside the piece of work it happened in. A
// panic in any goroutine ends the whole process, with every account and
// every other caller on it, and only that goroutine can stop it.
package recovery

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"runtime/debug"
)

// ErrPanic is the error of work that panicked. How far the work got is not
// known. It carries nothing of the panic, which may quote a message or name
// internals: that is in the log.
var ErrPanic = errors.New("the work panicked; see the log")

// Do runs f. A panic in it is logged with its stack under the work's name
// and returned as ErrPanic, so each caller treats it like any failure of
// that work: a loop pauses and goes on, a call answers. A nil log is the
// default one, so that a panic is never silent.
func Do(log *slog.Logger, name string, f func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			if log == nil {
				log = slog.Default()
			}
			log.Error("panic", "in", name, "panic", p, "stack", string(debug.Stack()))
			err = fmt.Errorf("%s: %w", name, ErrPanic)
		}
	}()
	return f()
}

// UnderWay reports whether a panic is unwinding this goroutine: true in a
// deferred function that runs because of a panic nobody has recovered yet,
// and in what it calls. A deferred function cannot tell otherwise without
// recovering the panic, which would take it from the code meant to handle
// it. While a panic unwinds, the runtime calls the deferred functions from
// runtime.gopanic, so that is looked for on the stack.
func UnderWay() bool {
	var pcs [64]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	for {
		f, more := frames.Next()
		if f.Function == "runtime.gopanic" {
			return true
		}
		if !more {
			return false
		}
	}
}

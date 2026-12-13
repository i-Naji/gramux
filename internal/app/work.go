package app

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/recovery"
)

// ErrStopping means that the service is stopping and begins nothing new.
var ErrStopping = engine.ErrStopping

// Work is everything that the service is at. It is asked before anything
// begins, so that a stop can end it in order: what only reads or waits ends at
// once, a change that has begun gets some time, and nothing runs on after the
// database is closed. A nil Work lets everything through.
type Work struct {
	log *slog.Logger

	// calm ends when the stop begins, and cut when what is left is given up.
	calm, cut       context.Context
	endCalm, endCut func()

	mu       sync.Mutex
	stopping bool
	running  map[string]int // what goes on now, by name
	writes   int
	// Set by Stop while it waits: closed when the last write is done, and when
	// everything is.
	settled, idle chan struct{}
}

// NewWork returns a Work that lets work in until Stop.
func NewWork(log *slog.Logger) *Work {
	w := &Work{log: log, running: map[string]int{}}
	calm, endCalm := context.WithCancelCause(context.Background())
	w.calm, w.endCalm = calm, func() { endCalm(ErrStopping) }
	w.cut, w.endCut = context.WithCancel(context.Background())
	return w
}

// admittedKey marks the context of a write that was let in, and has the context
// of who asked for it.
type admittedKey struct{}

func admitted(ctx context.Context) bool { return ctx.Value(admittedKey{}) != nil }

// enter counts one more under a name, unless the service is stopping. A part of
// a write that was let in belongs to it and is let in as well.
func (w *Work) enter(ctx context.Context, name string, write bool) (leave func(), err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopping && !(write && admitted(ctx)) {
		return nil, ErrStopping
	}
	w.running[name]++
	if write {
		w.writes++
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.running[name]--; w.running[name] == 0 {
				delete(w.running, name)
			}
			if write {
				w.writes--
			}
			if w.settled != nil && w.writes == 0 {
				close(w.settled)
				w.settled = nil
			}
			if w.idle != nil && len(w.running) == 0 {
				close(w.idle)
				w.idle = nil
			}
		})
	}, nil
}

// Read lets in work that changes nothing. Its context ends when the stop begins,
// or before with ctx. Call end when it is done.
func (w *Work) Read(ctx context.Context) (_ context.Context, end func(), err error) {
	if w == nil {
		return ctx, func() {}, nil
	}
	leave, err := w.enter(ctx, "read", false)
	if err != nil {
		return nil, nil, err
	}
	ctx, done := endsWith(ctx, w.calm)
	return ctx, func() { done(); leave() }, nil
}

// Write lets in work that changes something. It goes on when ctx ends, so that
// what came of it is put on record; only a deadline of ctx holds. A stop gives
// it some time and then ends its context. A write inside of one that was let
// in is a part of it.
func (w *Work) Write(ctx context.Context) (_ context.Context, end func(), err error) {
	if w == nil || admitted(ctx) {
		return ctx, func() {}, nil
	}
	leave, err := w.enter(ctx, "write", true)
	if err != nil {
		return nil, nil, err
	}
	out, done := w.writing(ctx)
	return out, func() { done(); leave() }, nil
}

// writing is the context of a write: the values and the deadline of ctx, and
// the end of the stop.
func (w *Work) writing(ctx context.Context) (context.Context, func()) {
	out := context.WithValue(context.WithoutCancel(ctx), admittedKey{}, ctx)
	stop := func() {}
	if at, ok := ctx.Deadline(); ok {
		out, stop = context.WithDeadline(out, at)
	}
	out, done := endsWith(out, w.cut)
	return out, func() { done(); stop() }
}

// Calm is ctx that also ends when the stop begins: for a pause in a write.
func (w *Work) Calm(ctx context.Context) (context.Context, func()) {
	if w == nil {
		return ctx, func() {}
	}
	return endsWith(ctx, w.calm)
}

// Waiting is ctx for the part of a call that only waits. It ends when the stop
// begins or the caller leaves, also in a write, which itself goes on then. A
// write that comes of the waiting is a new one.
func (w *Work) Waiting(ctx context.Context) (context.Context, func()) {
	out, done := w.Calm(ctx)
	if caller, ok := ctx.Value(admittedKey{}).(context.Context); ok {
		more, also := endsWith(context.WithValue(out, admittedKey{}, nil), caller)
		return more, func() { also(); done() }
	}
	return out, done
}

// Go runs f beside the caller. The context it gets ends when the stop begins,
// and the service does not end before f has returned. A panic in f is logged
// under the name.
func (w *Work) Go(name string, f func(ctx context.Context)) error {
	run := func(ctx context.Context) {
		var log *slog.Logger
		if w != nil {
			log = w.log
		}
		_ = recovery.Do(log, name, func() error { f(ctx); return nil })
	}
	if w == nil {
		go run(context.Background())
		return nil
	}
	leave, err := w.enter(context.Background(), name, false)
	if err != nil {
		return err
	}
	go func() {
		defer leave()
		run(w.calm)
	}()
	return nil
}

// GoWrite runs f beside the caller as a write of its own, with the values of ctx.
// It goes on when the caller is done.
func (w *Work) GoWrite(ctx context.Context, name string, f func(ctx context.Context)) error {
	if w == nil {
		go func() {
			_ = recovery.Do(nil, name, func() error { f(context.WithoutCancel(ctx)); return nil })
		}()
		return nil
	}
	leave, err := w.enter(ctx, name, true)
	if err != nil {
		return err
	}
	go func() {
		defer leave()
		ctx, done := w.writing(context.WithoutCancel(ctx))
		defer done()
		_ = recovery.Do(w.log, name, func() error { f(ctx); return nil })
	}()
	return nil
}

// Stopping reports whether a stop has begun.
func (w *Work) Stopping() bool { return w != nil && w.calm.Err() != nil }

// afterCut is how long Stop waits for what it has cut off.
const afterCut = 3 * time.Second

// Stop lets nothing more in and ends what reads and waits. Writes that were let
// in may go on until ctx ends; then they are ended too. It returns when all
// work is over. An error names what did not end.
func (w *Work) Stop(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	w.stopping = true
	if w.writes > 0 && w.settled == nil {
		w.settled = make(chan struct{})
	}
	settled := w.settled
	w.mu.Unlock()
	w.endCalm()
	if settled != nil {
		select {
		case <-settled:
		case <-ctx.Done():
			if w.log != nil {
				w.log.Warn("stopping: writes were cut off; what came of them is settled at the next start or by their key", "under_way", w.names())
			}
		}
	}
	w.endCut()
	w.mu.Lock()
	if len(w.running) > 0 && w.idle == nil {
		w.idle = make(chan struct{})
	}
	idle := w.idle
	w.mu.Unlock()
	if idle == nil {
		return nil
	}
	t := time.NewTimer(afterCut)
	defer t.Stop()
	select {
	case <-idle:
		return nil
	case <-t.C:
		return fmt.Errorf("stopping: still at work: %s", w.names())
	}
}

// names is what goes on now.
func (w *Work) names() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Join(slices.Sorted(maps.Keys(w.running)), ", ")
}

// endsWith is ctx that also ends with other, for the same reason.
func endsWith(ctx, other context.Context) (context.Context, func()) {
	out, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(other, func() { cancel(context.Cause(other)) })
	return out, func() { stop(); cancel(nil) }
}

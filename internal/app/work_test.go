package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
)

func TestAStopEndsReadsAtOnceAndWritesInTime(t *testing.T) {
	work := app.NewWork(nil)
	caller, leave := context.WithCancel(ctx)
	read, readDone, err := work.Read(caller)
	if err != nil {
		t.Fatal(err)
	}
	write, writeDone, err := work.Write(caller)
	if err != nil {
		t.Fatal(err)
	}
	waiting, over := work.Waiting(write)
	defer over()
	second, secondDone, _ := work.Write(ctx)
	still, over2 := work.Waiting(second)
	defer over2()
	leave()
	<-waiting.Done()
	if read.Err() == nil || write.Err() != nil || still.Err() != nil || engine.Stopped(waiting) || engine.WaitOver(waiting) == nil {
		t.Errorf("the caller left: read %v, write %v, another's wait %v", read.Err(), write.Err(), still.Err())
	}
	readDone()
	loop := make(chan struct{})
	if err := work.Go("loop", func(ctx context.Context) { <-ctx.Done(); close(loop) }); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- work.Stop(ctx) }()
	<-loop
	<-still.Done()
	if !engine.Stopped(still) || engine.WaitOver(still) != nil || write.Err() != nil {
		t.Errorf("while it stops: the wait %v, the write %v", context.Cause(still), write.Err())
	}
	// What belongs to a write that was let in is let in too, and nothing else.
	inner, innerDone, err := work.Write(write)
	if err != nil || inner.Err() != nil {
		t.Errorf("a part of the write: %v", err)
	}
	innerDone()
	part := make(chan struct{})
	if err := work.GoWrite(write, "part", func(context.Context) { <-part }); err != nil {
		t.Errorf("a part beside it: %v", err)
	}
	_, _, r := work.Read(ctx)
	_, _, w := work.Write(ctx)
	for name, err := range map[string]error{"a read": r, "a write": w, "a write after a wait": func() error { _, _, err := work.Write(still); return err }(),
		"work": work.Go("x", func(context.Context) {}), "a write beside": work.GoWrite(ctx, "x", func(context.Context) {})} {
		if !errors.Is(err, app.ErrStopping) || app.Code(err) != "stopping" {
			t.Errorf("%s: %v", name, err)
		}
	}
	writeDone()
	secondDone()
	select {
	case err := <-stopped:
		t.Fatalf("it stopped before the part of the write was done: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(part)
	if err := <-stopped; err != nil {
		t.Error(err)
	}
}

func TestAStopThatRunsOutOfTimeCutsWrites(t *testing.T) {
	work := app.NewWork(nil)
	write, done, _ := work.Write(ctx)
	go func() { <-write.Done(); done() }()
	grace, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if err := work.Stop(grace); err != nil || engine.Stopped(write) {
		t.Errorf("%v; a write that was cut off does not say that nothing was done: %v", err, context.Cause(write))
	}
}

// slowDelivery holds the message of a job.
type slowDelivery struct {
	engine.Research
	began, finish chan struct{}
}

func (s slowDelivery) Send(ctx context.Context, a engine.Account, id int64, text string) (int, error) {
	close(s.began)
	select {
	case <-s.finish:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	return s.Research.Send(ctx, a, id, text)
}

// A job's message that is on its way arrives, is on record, and the job goes on
// at the next start at once.
func TestAJobsMessageFinishesWhenTheServiceStops(t *testing.T) {
	w := newWorld(t)
	s := slowDelivery{w.eng, make(chan struct{}), make(chan struct{})}
	w.worker.Research, w.worker.Limits.PartUnits = s, 400 // several messages
	j := w.start(owner, w.base())
	if err := w.svc.Work.Go("worker", func(ctx context.Context) { _ = w.runner.Run(ctx) }); err != nil {
		t.Fatal(err)
	}
	<-s.began
	stopped := make(chan error, 1)
	go func() { stopped <- w.svc.Work.Stop(ctx) }()
	for !w.svc.Work.Stopping() {
		time.Sleep(time.Millisecond)
	}
	close(s.finish)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if got := w.status(owner, j.ID); got.State == "running" || len(w.eng.Sent) != 1 {
		t.Errorf("it stopped with the job %s, %d messages", got.State, len(w.eng.Sent))
	}
	w.worker.Research, w.worker.Work = w.eng, app.NewWork(nil)
	w.drain()
	if got := w.status(owner, j.ID); got.State != "done" || got.Delivery.Parts < 2 || got.Delivery.State != "sent" || len(w.eng.Sent) != got.Delivery.Parts {
		t.Errorf("afterwards: %s, delivery %+v, %d messages", got.State, got.Delivery, len(w.eng.Sent))
	}
}

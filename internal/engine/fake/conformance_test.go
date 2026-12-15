package fake

import (
	"errors"
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/enginetest"
	"github.com/i-Naji/gramux/internal/fixture"
)

func TestFakeSatisfiesTheEngineContract(t *testing.T) {
	enginetest.Run(t, "../../../testdata/fixture.json", func(_ *testing.T, f *fixture.Fixture) engine.Research { return New(f) })
	t.Run("pages of a chat", func(t *testing.T) { enginetest.RunHistory(t, load(t), t1, "user:501") })
	t.Run("a bot", func(t *testing.T) { enginetest.RunBotChat(t, load(t), t1, t2) })
	t.Run("one join request", func(t *testing.T) {
		e := load(t)
		for range 2 {
			if o, err := e.Join(ctx, t1, "C"); err != nil || o != engine.Requested {
				t.Fatalf("join C: %v %v", o, err)
			}
		}
		if n := e.Calls["join_request:C"]; n != 1 {
			t.Errorf("join requests sent to C = %d", n)
		}
	})
	t.Run("a source that was never granted", func(t *testing.T) {
		e := load(t)
		_, history := e.History(ctx, t1, "D", "")
		_, search := e.Search(ctx, t1, "D", "stable")
		if !errors.Is(history, engine.ErrDenied) || !errors.Is(search, engine.ErrDenied) {
			t.Errorf("history %v, search %v", history, search)
		}
	})
}

package fake

import (
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/enginetest"
	"github.com/i-Naji/gramux/internal/fixture"
)

func TestFakeSatisfiesTheEngineContract(t *testing.T) {
	enginetest.Run(t, "../../../testdata/fixture.json", func(_ *testing.T, f *fixture.Fixture) engine.Research { return New(f) })
}

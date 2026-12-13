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

func TestHistoryConformance(t *testing.T) {
	f, err := fixture.Load("../../../testdata/fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	enginetest.RunHistory(t, New(f), engine.Account{Tenant: "T1", User: "U1"}, "user:501")
}

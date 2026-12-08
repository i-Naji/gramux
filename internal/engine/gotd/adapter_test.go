package gotd_test

import (
	"context"
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
	"github.com/i-Naji/gramux/internal/fixture"
)

var (
	ctx = context.Background()
	t1  = engine.Account{Tenant: "T1", User: "U1"}
)

func lane(t *testing.T, path string) *script.Lane {
	t.Helper()
	f, err := fixture.Load("../../../testdata/fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	l, err := script.Open(f, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

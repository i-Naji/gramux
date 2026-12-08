package gotd_test

import (
	"errors"
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
)

func TestANameIsResolved(t *testing.T) {
	l, _ := listedLane(t)
	for name, want := range map[string]engine.Found{
		"@alice":      {ID: "user:501", Kind: "user", Title: "Alice", Username: "alice", InList: true},
		"weather_bot": {ID: "user:801", Kind: "bot", Title: "Weather", Username: "weather_bot", InList: true},
		"a_channel":   {Kind: "channel", Username: "a_channel"},
	} {
		got, err := l.Engine.ResolveName(ctx, t1, name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if want.ID == "" {
			want.ID, want.Title = got.ID, got.Title
		}
		if got != want {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
	if _, err := l.Engine.ResolveName(ctx, t1, "nobody_here"); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a name no one has: %v", err)
	}
}

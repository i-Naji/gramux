package app_test

import (
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
)

func TestParseWhen(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"48h":                  now.Add(-48 * time.Hour),
		"90m":                  now.Add(-90 * time.Minute),
		"7d":                   now.Add(-7 * 24 * time.Hour),
		"2w":                   now.Add(-14 * 24 * time.Hour),
		"2026-12-13":           time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC),
		"2026-12-13T08:00:00Z": time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC),
		"":                     {},
	} {
		got, err := app.ParseWhen("since", in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	for _, bad := range []string{"yesterday", "48", "-2h", "3y", "2026-13-01"} {
		if _, err := app.ParseWhen("since", bad, now); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

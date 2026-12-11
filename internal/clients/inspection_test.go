package clients

import (
	"context"
	"errors"
	"testing"
)

func TestInspectionFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		client, response string
		code             int
	}{
		{"codex", "broken config", 1},
		{"claude", "No MCP server named telegram", 2},
		{"codex", `{"transport":{"url":"https://gramux.example","env":{"command":"/bin/gramux"}}}`, 0},
		{"claude", "telegram:\n  Command: /other/gramux-backup\n  Args: mcp", 0},
	} {
		run := Runner{
			LookPath: func(name string) (string, error) { return name, nil },
			Run: func(_ context.Context, _ string, args []string) ([]byte, []byte, int, error) {
				if args[1] != "get" {
					t.Fatalf("unexpected change: %v", args)
				}
				return []byte(tc.response), nil, tc.code, nil
			},
		}
		c, err := New(tc.client, run, "", "")
		if err != nil {
			t.Fatal(err)
		}
		r := Registration{Name: "telegram", Command: "/bin/gramux", Args: []string{"mcp"}}
		for _, operation := range []func(context.Context, Registration, Options) (Outcome, error){c.Add, c.Remove} {
			_, err := operation(t.Context(), r, Options{})
			if err == nil || tc.code == 0 && !errors.Is(err, ErrConflict) {
				t.Errorf("%s: got %v", tc.client, err)
			}
		}
	}
}

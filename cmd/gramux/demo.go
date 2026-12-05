package main

import (
	"context"
	"fmt"
	"io"

	"github.com/i-Naji/gramux"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/fixture"
)

// demo lists the chats of the scripted account with the newest messages of
// each. It needs no network.
func demo(ctx context.Context, out io.Writer) error {
	f, err := fixture.Parse(gramux.Fixture)
	if err != nil {
		return err
	}
	eng := fake.New(f)
	a := engine.Account{Tenant: "T1", User: "U1"}
	page, err := eng.Chats(ctx, a, engine.ChatQuery{Limit: 20})
	if err != nil {
		return err
	}
	for _, c := range page.Chats {
		fmt.Fprintf(out, "%s (%s, %s), %d unread\n", c.Title, c.ID, c.Kind, c.Unread)
		ms, err := eng.ChatHistory(ctx, a, c.ID, engine.HistoryQuery{Limit: 3})
		if err != nil {
			return err
		}
		for _, m := range ms {
			who := m.From
			if m.Out {
				who = "you"
			}
			fmt.Fprintf(out, "  %s %s: %s\n", m.Date.Format("02 Jan 15:04"), who, m.Text)
		}
	}
	return nil
}

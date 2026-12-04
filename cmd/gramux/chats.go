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

var account = engine.Account{Tenant: "T1", User: "U1"}

func open() (engine.Chats, error) {
	f, err := fixture.Parse(gramux.Fixture)
	if err != nil {
		return nil, err
	}
	return fake.New(f), nil
}

func listChats(ctx context.Context, out io.Writer) error {
	eng, err := open()
	if err != nil {
		return err
	}
	page, err := eng.Chats(ctx, account, engine.ChatQuery{Limit: 20})
	if err != nil {
		return err
	}
	for _, c := range page.Chats {
		fmt.Fprintf(out, "%-12s %-8s %s, %d unread\n", c.ID, c.Kind, c.Title, c.Unread)
	}
	return nil
}

func readChat(ctx context.Context, out io.Writer, chat string) error {
	eng, err := open()
	if err != nil {
		return err
	}
	ms, err := eng.ChatHistory(ctx, account, chat, engine.HistoryQuery{Limit: 20})
	if err != nil {
		return err
	}
	for _, m := range ms {
		who := m.From
		if m.Out {
			who = "you"
		}
		text := m.Text
		if m.Media != "" {
			text = "[" + m.Media + "] " + text
		}
		fmt.Fprintf(out, "%s %s: %s\n", m.Date.Format("02 Jan 15:04"), who, text)
	}
	return nil
}

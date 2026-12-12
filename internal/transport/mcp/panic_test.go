package mcpapi_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

// broken panics when the chat list is read.
type broken struct{ *fake.Engine }

func (broken) Chats(context.Context, engine.Account, engine.ChatQuery) (engine.ChatPage, error) {
	panic("private words in a panic")
}

// safeLog is a log several goroutines write.
type safeLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *safeLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *safeLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func TestAPanicInAToolIsAnInternalErrorAndTheServiceLivesOn(t *testing.T) {
	w := New(t)
	log := &safeLog{}
	w.Service.Log = slog.New(slog.NewTextHandler(log, nil))
	w.Service.Chats = broken{w.Engine}
	s := connect(t, w, OwnerToken)
	out, res := call(t, s, "chats", map[string]any{"account": "U1"})
	if !res.IsError || out["code"] != "internal" {
		t.Errorf("the tool answered %v %s", out, text(res))
	}
	_, err := s.ReadResource(ctx, &mcp.ReadResourceParams{URI: "telegram://U1/chats"})
	if err == nil || !strings.Contains(err.Error(), "internal") {
		t.Errorf("the resource answered %v", err)
	}
	for _, told := range []string{text(res), err.Error()} {
		if strings.Contains(told, "private words") || strings.Contains(told, ".go:") {
			t.Errorf("the client was shown the panic: %s", told)
		}
	}
	if got := log.String(); !strings.Contains(got, "private words") || !strings.Contains(got, "panic_test.go") {
		t.Errorf("the log has no panic with its stack:\n%s", got)
	}
	if _, res := call(t, s, "access", map[string]any{}); res.IsError {
		t.Errorf("the next call: %s", text(res))
	}
}

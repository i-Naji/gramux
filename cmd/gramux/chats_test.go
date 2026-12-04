package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestChatsAndRead(t *testing.T) {
	var out bytes.Buffer
	if err := run(t.Context(), []string{"chats"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "user:501") {
		t.Errorf("chats:\n%s", out.String())
	}
	out.Reset()
	if err := run(t.Context(), []string{"read", "user:501"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Alice: message 0") {
		t.Errorf("read:\n%s", out.String())
	}
	if err := run(t.Context(), []string{"read", "user:1"}, &out); err == nil {
		t.Error("a chat that is not there was read")
	}
}

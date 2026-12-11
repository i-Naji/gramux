package app_test

import (
	"testing"

	"github.com/i-Naji/gramux/internal/app"
)

func TestASendReceiptNamesItsChat(t *testing.T) {
	w := sendWorld(t)
	res, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "hello", IdempotencyKey: "r1"})
	if err != nil || res.Chat != "user:502" || res.Bot != "user:502" {
		t.Fatalf("receipt: %+v %v", res, err)
	}
	again, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "hello", IdempotencyKey: "r1"})
	if err != nil || !again.Repeated || again.Chat != "user:502" {
		t.Errorf("repeated receipt: %+v %v", again, err)
	}
}

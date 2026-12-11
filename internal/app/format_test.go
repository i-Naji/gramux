package app_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/format"
)

func TestALongMarkdownTextGoesOutInPartsUnderOneKey(t *testing.T) {
	w := sendWorld(t)
	para := "**Section** with some words. " + strings.Repeat("word ", 300) // ~1530 units each
	text := para + "\n\n" + para + "\n\n" + para + "\n\n" + para           // ~6100 units
	req := app.ChatSendRequest{Text: text, Format: format.Markdown, IdempotencyKey: "long-1"}
	res, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", req)
	if err != nil || len(res.MessageIDs) != 2 || res.MessageID != res.MessageIDs[0] {
		t.Fatalf("long send: %+v %v", res, err)
	}
	if n := w.eng.SentTo("user:502"); n != 2 {
		t.Errorf("%d messages, want 2", n)
	}
	if got := w.eng.LastOptions.Entities; len(got) == 0 || got[0].Type != format.Bold {
		t.Errorf("the last part's formatting: %+v", got)
	}
	again, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", req)
	if err != nil || !again.Repeated || w.eng.SentTo("user:502") != 2 {
		t.Errorf("the same key again: %+v %v, %d sent", again, err, w.eng.SentTo("user:502"))
	}
	// A short formatted message is one part, with no list of ids.
	one, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "<b>hi</b>", Format: format.HTML, IdempotencyKey: "short"})
	if err != nil || one.MessageIDs != nil || w.eng.LastOptions.Entities[0].Length != 2 {
		t.Errorf("short html: %+v %v", one, err)
	}
	var input *app.InputError
	for name, r := range map[string]app.ChatSendRequest{
		"bad html":    {Text: "<script>x</script>", Format: format.HTML, IdempotencyKey: "e1"},
		"bad mode":    {Text: "x", Format: "rtf", IdempotencyKey: "e2"},
		"too long":    {Text: strings.Repeat("x ", 25000), IdempotencyKey: "e3"},
		"only markup": {Text: "<b></b>", Format: format.HTML, IdempotencyKey: "e4"},
	} {
		if _, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", r); !errors.As(err, &input) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAFormattedEditAndAPreview(t *testing.T) {
	w := sendWorld(t)
	res, err := w.svc.ChatSend(ctx, sender, "U1", "user:502", app.ChatSendRequest{Text: "draft", IdempotencyKey: "ed"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.ChatEdit(ctx, sender, "U1", "user:502", res.MessageID, app.EditRequest{Text: "**final**", Format: format.Markdown}); err != nil {
		t.Fatal(err)
	}
	if got := w.eng.LastEntities; len(got) != 1 || got[0].Type != format.Bold || got[0].Length != 5 {
		t.Errorf("edit formatting: %+v", got)
	}
	parts, err := w.svc.FormatPreview("> quoted\n**bold**", format.Markdown)
	if err != nil || len(parts) != 1 || parts[0].Text != "quoted\nbold" || len(parts[0].Entities) != 2 {
		t.Errorf("preview: %+v %v", parts, err)
	}
}

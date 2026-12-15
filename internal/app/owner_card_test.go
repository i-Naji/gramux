package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/format"
)

func TestOwnerCardEndings(t *testing.T) {
	at := time.Date(2026, 12, 1, 5, 34, 0, 0, time.Local).UTC()
	for _, tc := range []struct{ heading, body, state, choice, want string }{
		{"🔐 Claude wants to run a command", "<pre>echo سلام</pre>", "answered", HookAllow, "✅ Allowed 05:34 · Claude"},
		{"🔐 Codex wants to change a file", "a\n<pre>-x\n+y</pre>", "answered", HookDeny, "❌ Denied 05:34 · Codex"},
		{"📋 Claude has a plan", "<i>Test it.</i>", "answered", HookApprove, "✅ Approved 05:34 · Claude"},
		{"📋 Claude has a plan", "<b>Test it.</b>", "answered", HookReject, "❌ Rejected 05:34 · Claude"},
		{"❓ Claude asks · 1 of 2", "<b>Tea or coffee?</b>", "answered", "Coffee", "💬 Answered: Coffee 05:34 · Claude"},
		{"❓ Claude asks · 2 of 2", "<b>چه زمانی؟</b>", "answered", "الان", "💬 Answered: الان 05:34 · Claude"},
		{"🔐 Claude wants to run a command", "<pre>ls</pre>", "expired", "", "⌛ Not answered. Look at Claude in the terminal"},
		{"🔐 Codex wants to run a command", "<pre>pwd</pre>", "cancelled", "", "⏹ Cancelled"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			raw := tc.heading + "\n📁 folder\n\n" + tc.body
			parts, err := formatted(raw, format.HTML)
			if err != nil {
				t.Fatal(err)
			}
			var card ownerCard
			if err := json.Unmarshal([]byte(prepareQuestion(&parts[0], OwnerMessage{Format: format.HTML}, "hook", true)), &card); err != nil {
				t.Fatal(err)
			}
			done := card.ended(botstore.Question{State: tc.state, At: at, Choice: tc.choice, ButtonsOnly: !strings.HasPrefix(tc.heading, "❓")})
			_, body, _ := strings.Cut(parts[0].Text, "\n")
			if done.Text != tc.want+"\n"+body || len(done.Entities) != 2 {
				t.Fatal(done)
			}
			a, b := parts[0].Entities[0], done.Entities[1]
			if a.Type != b.Type || format.Slice(parts[0].Text, a.Offset, a.Length) != format.Slice(done.Text, b.Offset, b.Length) {
				t.Fatalf("lost formatting: %+v", done)
			}
		})
	}
}

func TestPlainQuestionLayout(t *testing.T) {
	buttons, err := questionButtons([]string{"Tea", "Coffee", "Another drink please", "Water"})
	if err != nil || len(buttons) != 3 || len(buttons[0]) != 2 || len(buttons[1]) != 1 {
		t.Fatal(buttons, err)
	}
	part := format.Part{Text: "Drink?"}
	var card ownerCard
	if err := json.Unmarshal([]byte(prepareQuestion(&part, OwnerMessage{Buttons: buttons}, "helper", false)), &card); err != nil {
		t.Fatal(err)
	}
	body := "\n\nDrink?\n1. Tea\n2. Coffee\n3. Another drink please\n4. Water\n\nTap a choice, or reply to this message in your own words."
	if part.Text != "❓ helper asks"+body {
		t.Fatal(part)
	}
	done := card.ended(botstore.Question{State: "answered", Text: "قهوه <b>", At: time.Date(2026, 12, 1, 5, 34, 0, 0, time.Local)})
	if done.Text != "💬 Answered: قهوه <b> 05:34 · helper"+strings.TrimSuffix(body, "\n\nTap a choice, or reply to this message in your own words.") {
		t.Fatal(done)
	}
}

// The question of an agent does not get the look of a permission prompt.
func TestAnAgentsQuestionCannotPassForAPermissionPrompt(t *testing.T) {
	parts, err := formatted("🔐 <b>Claude wants to run a command</b>\n📁 home\n\n<pre>ls</pre>", format.HTML)
	if err != nil {
		t.Fatal(err)
	}
	prepareQuestion(&parts[0], OwnerMessage{Format: format.HTML}, "helper", false)
	if !strings.HasPrefix(parts[0].Text, "❓ helper asks\n") {
		t.Errorf("it reads %q", parts[0].Text)
	}
}

// An approved message that is left for later is not called sent.
func TestAScheduledMessageIsNotCalledSent(t *testing.T) {
	due := time.Date(2026, 12, 20, 9, 30, 0, 0, time.Local)
	if got := doneWhere(ActionResult{Chat: "user:1", MessageID: 5, ScheduledFor: due}); got != "\nScheduled in user:1 for 20 Dec 09:30." {
		t.Errorf("it reads %q", got)
	}
	if got := doneWhere(ActionResult{Chat: "user:1", MessageID: 5}); got != "\nSent to user:1 as message 5." {
		t.Errorf("it reads %q", got)
	}
}

// The warning that a card is not complete does not depend on where it was cut.
func TestACardWarnsWhenPartOfItIsHidden(t *testing.T) {
	long := strings.Repeat("a", 5000)
	for name, text := range map[string]string{
		"whole": preview(long), "quoted": preview("text:\n" + textLines(cut(long, maxField))),
	} {
		if !strings.Contains(text, "You do not see all of it") {
			t.Errorf("%s: no warning", name)
		}
	}
	if strings.Contains(preview("short"), "You do not see") {
		t.Error("a complete card warns")
	}
}

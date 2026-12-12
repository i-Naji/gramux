package enginetest

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/botscript"
)

// RunBotChat checks an engine's bot conversation against the scripted shop
// bot. a and other are two accounts that can both reach the bot.
func RunBotChat(t *testing.T, e engine.BotChat, a, other engine.Account) {
	t.Helper()
	ctx := context.Background()
	const bot = botscript.Username
	read := func(after int) []engine.ChatMessage {
		t.Helper()
		ms, err := e.BotMessages(ctx, a, bot, after, 50)
		if err != nil {
			t.Fatalf("read after %d: %v", after, err)
		}
		return ms
	}
	texts := func(rows [][]engine.Button) (out [][]string) {
		for _, row := range rows {
			var r []string
			for _, b := range row {
				r = append(r, b.Text)
			}
			out = append(out, r)
		}
		return out
	}
	press := func(msg, row, col int, expect string) (engine.CallbackAnswer, error) {
		return e.PressButton(ctx, a, bot, msg, row, col, expect, "")
	}

	info, err := e.ResolveBot(ctx, a, "@Shop_Bot")
	if err != nil || info.Username != bot || info.Title != botscript.Title {
		t.Fatalf("resolve: %+v %v", info, err)
	}
	// A person's account and a channel are never targets.
	for _, notABot := range []string{"@nobody_bot", "@a_channel", "@" + botscript.Person, "shop_bot", ""} {
		if _, err := e.ResolveBot(ctx, a, notABot); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("resolve %q: %v, want ErrNotFound", notABot, err)
		}
	}
	if ms := read(0); len(ms) != 0 {
		t.Fatalf("a chat nobody started has %d messages", len(ms))
	}

	started, err := e.StartBot(ctx, a, bot, 1, "")
	if err != nil || started == 0 {
		t.Fatalf("start: %d %v", started, err)
	}
	ms := read(0)
	if len(ms) != 2 || !ms[0].Out || ms[0].Text != "/start" || ms[0].ID != started || ms[1].Out {
		t.Fatalf("after /start: %+v", ms)
	}
	menu := ms[1]
	if want := [][]string{{"Plans", "Help"}, {"Website"}}; !reflect.DeepEqual(texts(menu.Buttons), want) {
		t.Fatalf("menu buttons %v, want %v", texts(menu.Buttons), want)
	}
	if b := menu.Buttons[0][0]; b.Kind != engine.ButtonCallback {
		t.Errorf("Plans is %q, want a callback button", b.Kind)
	}
	if b := menu.Buttons[1][0]; b.Kind != engine.ButtonURL || b.URL != "https://example.org/shop" {
		t.Errorf("Website button %+v", b)
	}

	// A link is shown, never followed.
	if _, err := press(menu.ID, 1, 0, "Website"); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("pressing a link button: %v, want ErrRejected", err)
	}
	// A toast.
	if ans, err := press(menu.ID, 0, 1, "Help"); err != nil || ans.Text != "Send /start to begin" || ans.Alert {
		t.Errorf("help: %+v %v", ans, err)
	}
	// A press that edits the message in place.
	if ans, err := press(menu.ID, 0, 0, "Plans"); err != nil || ans.Text != "" {
		t.Fatalf("plans: %+v %v", ans, err)
	}
	ms = read(0)
	if len(ms) != 2 || ms[1].ID != menu.ID || ms[1].Text != "Plans:" || ms[1].Edited.IsZero() {
		t.Fatalf("after Plans: %+v", ms)
	}
	if want := [][]string{{"1 month", "3 months"}, {"Back"}}; !reflect.DeepEqual(texts(ms[1].Buttons), want) {
		t.Fatalf("plan buttons %v", texts(ms[1].Buttons))
	}
	// The keyboard changed under the caller: the old button is not pressed.
	if _, err := press(menu.ID, 0, 0, "Plans"); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("pressing a button that changed: %v, want ErrRejected", err)
	}
	for _, miss := range [][3]int{{menu.ID, 5, 0}, {menu.ID, 0, 9}, {menu.ID + 500, 0, 0}, {started, 0, 0}} {
		if _, err := press(miss[0], miss[1], miss[2], "1 month"); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("press %v: %v, want ErrNotFound", miss, err)
		}
	}
	if got := read(menu.ID); len(got) != 0 {
		t.Fatalf("refused presses changed the chat: %+v", got)
	}

	// A press the bot answers with a dialog and a new message.
	ans, err := press(menu.ID, 0, 0, "1 month")
	if err != nil || ans.Text != "Order created" || !ans.Alert {
		t.Fatalf("order: %+v %v", ans, err)
	}
	fresh := read(menu.ID)
	if len(fresh) != 1 || fresh[0].Out || !strings.HasPrefix(fresh[0].Text, "Order #1 for 1 month") {
		t.Fatalf("after the order: %+v", fresh)
	}
	if want := [][]string{{"Cancel order"}}; !reflect.DeepEqual(fresh[0].Keyboard, want) {
		t.Errorf("reply keyboard %v, want %v", fresh[0].Keyboard, want)
	}

	sent, err := e.SendToBot(ctx, a, bot, 2, "Cancel order")
	if err != nil || sent <= fresh[0].ID {
		t.Fatalf("send: %d %v", sent, err)
	}
	if _, err := e.SendToBot(ctx, a, bot, 2, "Cancel order"); !errors.Is(err, engine.ErrDuplicateSend) {
		t.Errorf("the same identifier again: %v, want ErrDuplicateSend", err)
	}
	tail := read(fresh[0].ID)
	if len(tail) != 2 || tail[0].ID != sent || tail[1].Text != "Order cancelled." {
		t.Fatalf("after the send: %+v", tail)
	}

	if last, err := e.BotMessages(ctx, a, bot, 0, 2); err != nil || len(last) != 2 || last[1].ID != tail[1].ID || last[0].ID != sent {
		t.Errorf("newest two: %+v %v", last, err)
	}

	if _, err := e.StartBot(ctx, a, bot, 3, "ref42"); err != nil {
		t.Fatal(err)
	}
	if again := read(tail[1].ID); len(again) != 2 || !strings.Contains(again[1].Text, "ref42") {
		t.Errorf("start with a parameter: %+v", again)
	}

	// The chat belongs to the account.
	if theirs, err := e.BotMessages(ctx, other, bot, 0, 50); err != nil || len(theirs) != 0 {
		t.Errorf("another account sees %d messages of this chat (%v)", len(theirs), err)
	}
}

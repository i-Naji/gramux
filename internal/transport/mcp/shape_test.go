package mcpapi_test

import (
	"encoding/json"
	"strings"
	"testing"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func TestCompactOutputIsOneLinePerMessageAndMuchSmaller(t *testing.T) {
	w := New(t)
	s := connect(t, w, OwnerToken)
	full, res := call(t, s, "read", map[string]any{"chat": "user:501"})
	if res.IsError {
		t.Fatal(text(res))
	}
	compact, res := call(t, s, "read", map[string]any{"chat": "user:501", "format": "compact"})
	if res.IsError {
		t.Fatal(text(res))
	}
	lines, ok := compact["messages"].([]any)
	if !ok || len(lines) == 0 {
		t.Fatalf("compact messages: %v", compact["messages"])
	}
	all := ""
	for _, l := range lines {
		all += l.(string) + "\n"
	}
	for _, want := range []string{"7 2026-12-09 ", " Alice: message 0", "[photo]", " me: "} {
		if !strings.Contains(all, want) {
			t.Errorf("compact lacks %q:\n%s", want, all)
		}
	}
	if strings.Count(all, "2026-12-09") != 1 {
		t.Errorf("the day should be written once:\n%s", all)
	}
	senders, _ := compact["senders"].(map[string]any)
	if alice, _ := senders["Alice"].(map[string]any); alice["id"] != "user:501" || alice["username"] != "@alice" {
		t.Errorf("senders: %v", compact["senders"])
	}
	// The paging fields stay.
	if compact["chat"] != "user:501" || compact["newest_id"] == nil {
		t.Errorf("paging fields: %v", compact)
	}
	fullSize, _ := json.Marshal(full)
	compactSize, _ := json.Marshal(compact)
	t.Logf("read user:501: full %d bytes, compact %d bytes", len(fullSize), len(compactSize))
	if len(compactSize)*10 > len(fullSize)*6 {
		t.Errorf("compact is %d bytes against %d full; want at least 40%% smaller", len(compactSize), len(fullSize))
	}
}

func TestTextMaxFieldsAndBadOutputOptions(t *testing.T) {
	w := New(t)
	s := connect(t, w, OwnerToken)
	cut, res := call(t, s, "read", map[string]any{"chat": "user:501", "text_max": 3, "fields": []string{"text"}})
	if res.IsError {
		t.Fatal(text(res))
	}
	for _, m := range cut["messages"].([]any) {
		msg := m.(map[string]any)
		if len(msg) > 2 || msg["id"] == nil {
			t.Errorf("fields kept: %v", msg)
		}
		if tx, _ := msg["text"].(string); len([]rune(tx)) > 4 {
			t.Errorf("text not cut: %q", tx)
		}
	}
	for name, args := range map[string]map[string]any{
		"format":         {"chat": "user:501", "format": "yaml"},
		"text_max":       {"chat": "user:501", "text_max": -1},
		"unknown field":  {"chat": "user:501", "fields": []string{"secret"}},
		"fields+compact": {"chat": "user:501", "format": "compact", "fields": []string{"text"}},
	} {
		if _, res := call(t, s, "read", args); !res.IsError || !strings.Contains(text(res), "invalid_request") {
			t.Errorf("%s: %s", name, text(res))
		}
	}
	// Results that are not message lists pass through unchanged.
	if _, res := call(t, s, "inbox", map[string]any{"format": "compact"}); res.IsError {
		t.Errorf("compact inbox: %s", text(res))
	}
}

func TestAWindowedCompactReadOverMCP(t *testing.T) {
	w := New(t)
	s := connect(t, w, OwnerToken)
	out, res := call(t, s, "read", map[string]any{"chat": "user:501", "since": "2h", "format": "compact"})
	if res.IsError {
		t.Fatal(text(res))
	}
	win, _ := out["window"].(map[string]any)
	if win == nil || win["complete"] != true {
		t.Errorf("window: %v", out["window"])
	}
	if lines, _ := out["messages"].([]any); len(lines) == 0 {
		t.Errorf("no messages in the window: %v", out)
	}
	if _, res := call(t, s, "read", map[string]any{"chat": "user:501", "since": "yesterday"}); !res.IsError || !strings.Contains(text(res), "since") {
		t.Errorf("a bad since: %s", text(res))
	}
	if _, res := call(t, s, "search", map[string]any{"chat": "user:501", "q": "message", "since": "48h"}); res.IsError {
		t.Errorf("windowed search: %s", text(res))
	}
}

func TestFormatPreviewOverMCP(t *testing.T) {
	w := New(t)
	s := connectQuery(t, w, OwnerToken, "?tools=format_preview")
	out, res := call(t, s, "format_preview", map[string]any{"text": "**hi** [x](https://x.y)", "format": "markdown"})
	if res.IsError {
		t.Fatal(text(res))
	}
	parts, _ := out["parts"].([]any)
	if len(parts) != 1 || parts[0].(map[string]any)["text"] != "hi x" {
		t.Errorf("preview: %v", out)
	}
}

func TestAnAccountArgumentIsDroppedForToolsWithoutOne(t *testing.T) {
	w := New(t)
	s := connect(t, w, OwnerToken)
	if _, res := call(t, s, "format_preview", map[string]any{"text": "hi", "account": "U1"}); res.IsError {
		t.Errorf("format_preview with account: %s", text(res))
	}
}

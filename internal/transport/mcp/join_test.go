package mcpapi_test

import (
	"slices"
	"strings"
	"testing"

	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func TestTheJoinToolIsOfferedToACallerWhoMayJoin(t *testing.T) {
	w := New(t)
	if !slices.Contains(toolNames(t, w, OwnerToken), "channel_join") {
		t.Errorf("a caller with the join scope is not offered channel_join: %v", toolNames(t, w, OwnerToken))
	}
	for _, token := range []string{AgentToken, TalkerToken} {
		if slices.Contains(toolNames(t, w, token), "channel_join") {
			t.Errorf("%s has no join scope and is offered channel_join", token)
		}
	}
	s := connect(t, w, OwnerToken)
	joined, res := call(t, s, "channel_join", map[string]any{"account": "U1", "source": "@a_channel"})
	if res.IsError || joined["state"] != "joined" || joined["source"] != "@a_channel" {
		t.Fatalf("channel_join: %s %v", text(res), joined)
	}
	if again, res := call(t, s, "channel_join", map[string]any{"account": "U1", "source": "t.me/a_channel"}); res.IsError || again["state"] != "already_member" {
		t.Errorf("channel_join again: %s", text(res))
	}
	if _, res := call(t, s, "channel_join", map[string]any{"account": "U2", "source": "@a_channel"}); !res.IsError || !strings.HasPrefix(text(res), "forbidden") {
		t.Errorf("joining with another tenant's account: %s", text(res))
	}
	if _, res := call(t, s, "channel_join", map[string]any{"account": "U1", "source": "nothing"}); !res.IsError || !strings.HasPrefix(text(res), "invalid_request: source") {
		t.Errorf("a source that is no channel: %s", text(res))
	}
}

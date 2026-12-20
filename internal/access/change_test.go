package access

import (
	"slices"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/config"
)

func apply(t *testing.T, c Change, tok config.Token) config.Token {
	t.Helper()
	got, err := c.Apply(tok)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestAChangeKeepsWhatItDoesNotName(t *testing.T) {
	t0 := config.Token{Name: "a", Tenant: "home", Accounts: []string{"main"}, Scopes: []string{"chats", "read"},
		ReadChats: []string{"user:1"}, ExpiresAt: "2030-01-01T00:00:00Z", Approve: []string{"send"}}
	got := apply(t, Change{Allow: Lists{Read: []string{"user:2", "user:1"}, Send: []string{"me"}}, Files: true}, t0)
	if !slices.Equal(got.ReadChats, []string{"user:1", "user:2"}) || !slices.Equal(got.SendTo, []string{"me"}) {
		t.Fatalf("lists %v %v", got.ReadChats, got.SendTo)
	}
	if !slices.Equal(got.Scopes, []string{"chats", "read", "send", "files"}) {
		t.Fatalf("scopes %v", got.Scopes)
	}
	if got.ExpiresAt != t0.ExpiresAt || !slices.Equal(got.Approve, t0.Approve) {
		t.Fatal("the change lost the expiry or the approvals")
	}
	if !slices.Equal(t0.ReadChats, []string{"user:1"}) || !slices.Equal(t0.Scopes, []string{"chats", "read"}) {
		t.Fatal("the change altered the access it was given")
	}
	// Taking every recipient away takes sending away; taking every chat away
	// takes reading and downloading away.
	less := apply(t, Change{Remove: Lists{Read: []string{"user:1", "user:2"}, Send: []string{"me"}}}, got)
	if !slices.Equal(less.Scopes, []string{"chats"}) || len(less.ReadChats)+len(less.SendTo) != 0 {
		t.Fatalf("after taking all: %+v", less)
	}
	if got := apply(t, Change{RemoveFiles: true}, got); slices.Contains(got.Scopes, "files") {
		t.Error("files stayed")
	}
}

func TestAChangeRefusesWhatCannotBe(t *testing.T) {
	reader := config.Token{Name: "a", Scopes: []string{"chats"}}
	one := config.Token{Name: "a", Scopes: []string{"read"}, ReadChats: []string{"user:1"}, ReadBlocks: []string{"@Bob_1"}}
	for name, c := range map[string]struct {
		change Change
		on     config.Token
		says   string
	}{
		"the owner's access":  {Change{Allow: Lists{Read: []string{"me"}}}, Owner("owner", "home", []string{"main"}, "h"), "owner's access"},
		"files without chats": {Change{Files: true}, reader, "reads none"},
		"no chat":             {Change{Allow: Lists{Read: []string{"not a chat"}}}, reader, "not a chat id"},
		"a block of all":      {Change{Block: Lists{Read: []string{"*"}}}, reader, "a block names chats"},
		"nothing left":        {Change{Remove: Lists{Read: []string{"user:1"}}}, one, "gramux access revoke a"},
		"a blocked chat":      {Change{Allow: Lists{Read: []string{"@bob_1"}}}, one, "gramux access unblock a read @bob_1"},
	} {
		got, err := c.change.Apply(c.on)
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
		if !Same(got, c.on) {
			t.Errorf("%s: a refused change changed it: %+v", name, got)
		}
	}
}

func TestAllowingAChatDoesNotAddTheChatList(t *testing.T) {
	got := apply(t, Change{Allow: Lists{Read: []string{"user:2"}}}, config.Token{Name: "a", Scopes: []string{"read"}, ReadChats: []string{"user:1"}})
	if slices.Contains(got.Scopes, "chats") {
		t.Fatalf("one chat gave the whole chat list: %v", got.Scopes)
	}
}

func TestTheLastChatTakesWhatDependsOnItAndLeavesBlocks(t *testing.T) {
	busy := config.Token{Name: "a", Scopes: []string{"chats", "read", "mark", "organize", "files", "send", "delete"},
		ReadChats: []string{"user:1"}, SendTo: []string{"user:1"}, ReadBlocks: []string{"user:9"}}
	got := apply(t, Change{Remove: Lists{Read: []string{"user:1"}, Send: []string{"user:1"}}}, busy)
	if !slices.Equal(got.Scopes, []string{"chats"}) || !slices.Equal(got.ReadBlocks, busy.ReadBlocks) {
		t.Fatalf("left: %+v", got)
	}
	// The block holds when chats are allowed again.
	if all := apply(t, Change{Allow: Lists{Read: []string{"*"}}}, got); !slices.Equal(all.ReadBlocks, busy.ReadBlocks) {
		t.Errorf("%+v", all)
	}
}

// Allowing and blocking are kept apart: neither removing nor allowing makes or
// ends a block, and what was allowed counts again after one.
func TestABlockIsOnlyWhatWasBlocked(t *testing.T) {
	tok := config.Token{Name: "a", Scopes: []string{"chats"}}
	tok = apply(t, Change{Block: Lists{Read: []string{"user:1", "@Bob_1"}, Send: []string{"user:1"}}}, tok)
	tok = apply(t, Change{Allow: Lists{Read: []string{"*", "user:2"}}}, tok)
	if !slices.Equal(tok.ReadBlocks, []string{"user:1", "@Bob_1"}) || !slices.Equal(tok.ReadChats, []string{"*", "user:2"}) || !slices.Equal(tok.SendBlocks, []string{"user:1"}) {
		t.Fatalf("%+v", tok)
	}
	removed := apply(t, Change{Remove: Lists{Read: []string{"user:5"}}}, tok)
	if !Same(removed, tok) {
		t.Errorf("removing a chat that is not named: %+v", removed)
	}
	if got := Open([]string{"user:5", "user:1", "*"}, tok.ReadChats, tok.ReadBlocks); !slices.Equal(got, []string{"user:5"}) {
		t.Errorf("still open: %v", got)
	}
	// Every chat goes and the named ones stay.
	if got := apply(t, Change{Remove: Lists{Read: []string{"*"}}}, tok); !slices.Equal(got.ReadChats, []string{"user:2"}) || !slices.Contains(got.Scopes, "read") {
		t.Errorf("after all was removed: %+v", got)
	}
	blocked := apply(t, Change{Block: Lists{Read: []string{"user:2"}}}, tok)
	if back := apply(t, Change{Unblock: Lists{Read: []string{"user:2"}}}, blocked); !Same(back, tok) {
		t.Errorf("blocked and unblocked: %+v", back)
	}
	// Names are the same in any capitals.
	if got := apply(t, Change{Unblock: Lists{Read: []string{"@BOB_1"}}}, tok); !slices.Equal(got.ReadBlocks, []string{"user:1"}) {
		t.Errorf("%v", got.ReadBlocks)
	}
	if got := apply(t, Change{Unblock: Lists{Read: []string{"@bob_1"}}, Allow: Lists{Read: []string{"@Bob_1"}}}, tok); !slices.Contains(got.ReadChats, "@Bob_1") {
		t.Errorf("%v", got.ReadChats)
	}
}

func TestADescriptionNamesEveryBlock(t *testing.T) {
	quiet := config.Token{Name: "a", Scopes: []string{"chats"}, ReadBlocks: []string{"user:1", "user:2", "user:3", "user:4", "user:5", "user:6", "user:7"}}
	if s := Describe(quiet); !strings.Contains(s, "chat list") || !strings.Contains(s, "never reads user:1, user:2, user:3, user:4, user:5, user:6, user:7") {
		t.Error(s)
	}
	if s := Describe(config.Token{Name: "a", Scopes: []string{"read"}, ReadChats: []string{"*", "user:777000"}}); !strings.Contains(s, "every chat, also login codes") {
		t.Error(s)
	}
}

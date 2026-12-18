package access

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/caps"
)

func TestProfilesMapToTheNarrowestScopes(t *testing.T) {
	base := Request{Name: "a", Tenant: "T1", Accounts: []string{"U1"}}
	cases := []struct {
		name   string
		edit   func(*Request)
		scopes []string
		tools  string
		ro     bool
	}{
		{"read-only", func(r *Request) { r.ReadChats = []string{"user:501"} }, []string{"chats", "read"}, "core", true},
		{"reply", func(r *Request) { r.Profile, r.ReadChats, r.SendTo = Reply, []string{"user:501"}, []string{"user:501"} }, []string{"chats", "read", "send"}, "core", false},
		{"research", func(r *Request) { r.Profile, r.Sources = Research, []string{"@a_channel"} }, []string{"research", "evidence"}, "research", false},
		{"research with opt-ins", func(r *Request) {
			r.Profile, r.Sources, r.Join, r.Deliver = Research, []string{"@a_channel"}, true, true
		}, []string{"research", "evidence", "join", "deliver"}, "research", false},
		{"files", func(r *Request) { r.ReadChats, r.Files = []string{"user:501"}, true }, []string{"chats", "read", "files"}, "core", false},
		{"custom bots", func(r *Request) { r.Profile, r.Scopes, r.Bots = Custom, []string{"interact"}, []string{"@shop_bot"} }, []string{"interact"}, "bots", false},
	}
	for _, c := range cases {
		r := base
		c.edit(&r)
		tok, err := Token(r, "h")
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !slices.Equal(tok.Scopes, c.scopes) {
			t.Errorf("%s: scopes %v", c.name, tok.Scopes)
		}
		if got := Tools(tok.Scopes); got != c.tools {
			t.Errorf("%s: tools %s", c.name, got)
		}
		if ReadOnlyScopes(tok.Scopes) != c.ro {
			t.Errorf("%s: read-only %v", c.name, !c.ro)
		}
	}
}

func TestRequestsOutsidePolicyAreRefused(t *testing.T) {
	base := Request{Name: "a", Tenant: "T1", Accounts: []string{"U1"}}
	cases := map[string]func(*Request){
		"no accounts":         func(r *Request) { r.Accounts, r.ReadChats = nil, []string{"user:1"} },
		"read without chats":  func(r *Request) {},
		"read-only sends":     func(r *Request) { r.ReadChats, r.SendTo = []string{"user:1"}, []string{"user:1"} },
		"reply without send":  func(r *Request) { r.Profile, r.ReadChats = Reply, []string{"user:1"} },
		"except nothing":      func(r *Request) { r.ReadChats, r.SendExcept = []string{"*"}, []string{"user:1"} },
		"except everything":   func(r *Request) { r.ReadChats, r.ReadExcept = []string{"*"}, []string{"*"} },
		"both in and out":     func(r *Request) { r.ReadChats, r.ReadExcept = []string{"@Alice_1"}, []string{"@alice_1"} },
		"research no sources": func(r *Request) { r.Profile = Research },
		"agent gets accounts": func(r *Request) { r.Profile, r.Scopes = Custom, []string{"accounts"} },
		"unknown scope":       func(r *Request) { r.Profile, r.Scopes = Custom, []string{"root"} },
		"join without research": func(r *Request) {
			r.ReadChats, r.Join = []string{"user:1"}, true
		},
		"star with others": func(r *Request) { r.ReadChats = []string{"*", "user:1"} },
		"bad chat id":      func(r *Request) { r.ReadChats = []string{"user:abc"} },
		"bots without interact": func(r *Request) {
			r.ReadChats, r.Bots = []string{"user:1"}, []string{"@x_bot"}
		},
		"unknown profile": func(r *Request) { r.Profile = "root" },
	}
	for name, edit := range cases {
		r := base
		edit(&r)
		if tok, err := Token(r, "h"); err == nil {
			t.Errorf("%s: accepted %+v", name, tok)
		}
	}
}

func TestSameIgnoresHashAndOrder(t *testing.T) {
	a, _ := Token(Request{Name: "a", Tenant: "T", Accounts: []string{"U1", "U2"}, ReadChats: []string{"user:1", "user:2"}}, "h1")
	b, _ := Token(Request{Name: "a", Tenant: "T", Accounts: []string{"U2", "U1"}, ReadChats: []string{"user:2", "user:1"}}, "h2")
	if !Same(a, b) {
		t.Error("same permissions differ")
	}
	c, _ := Token(Request{Name: "a", Tenant: "T", Accounts: []string{"U1", "U2"}, ReadChats: []string{"user:1"}}, "h1")
	if Same(a, c) {
		t.Error("narrower permissions look the same")
	}
	if Account(a) != "" || Account(Owner("o", "T", []string{"U1"}, "h")) != "U1" {
		t.Error("account binding")
	}
	if !strings.Contains(Describe(a), "read-only") || !strings.Contains(Describe(Owner("o", "T", nil, "h")), "owner") {
		t.Error("describe")
	}
}

func TestExpiryAndCapsArePartOfTheSameAccess(t *testing.T) {
	base := Request{Name: "a", Tenant: "T", Accounts: []string{"qr"}, ReadChats: []string{"me"}}
	plain, _ := Token(base, "h")
	later := base
	later.Expires = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	expiring, _ := Token(later, "h")
	capped := base
	capped.Caps = caps.Limits{PerHour: 5}
	limited, _ := Token(capped, "h")
	if Same(plain, expiring) || Same(plain, limited) || !Same(limited, limited) {
		t.Error("an expiry or a cap was not told apart")
	}
	if !strings.Contains(Describe(expiring), "expires 2027-01-01T00:00:00Z") || !strings.Contains(Describe(limited), "at most 5 messages an hour") {
		t.Errorf("described: %s / %s", Describe(expiring), Describe(limited))
	}
}

package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/config"
)

func TestAccountsConnectOnDemandUnlessToldOtherwise(t *testing.T) {
	c, err := config.Load(write(t, valid))
	if err != nil {
		t.Fatal(err)
	}
	if c.Idle() != 20*time.Minute {
		t.Errorf("default idle: %v, want 20m", c.Idle())
	}
	always := strings.Replace(valid, `"engine": "gotd",`, `"engine": "gotd", "connection": {"idle_minutes": 0},`, 1)
	if c, err := config.Load(write(t, always)); err != nil || c.Idle() != 0 {
		t.Errorf("idle_minutes 0: %v %v", c, err)
	}
	five := strings.Replace(valid, `"engine": "gotd",`, `"engine": "gotd", "connection": {"idle_minutes": 5},`, 1)
	if c, err := config.Load(write(t, five)); err != nil || c.Idle() != 5*time.Minute {
		t.Errorf("idle_minutes 5: %v", err)
	}
	negative := strings.Replace(valid, `"engine": "gotd",`, `"engine": "gotd", "connection": {"idle_minutes": -1},`, 1)
	if _, err := config.Load(write(t, negative)); err == nil {
		t.Error("a negative idle time was accepted")
	}
}

func TestATokenThatReadsChatsListsThem(t *testing.T) {
	body := strings.Replace(valid, `"scopes": ["chats"]}`,
		`"scopes": ["chats", "read"], "read_chats": ["user:501", "chat:7"]}`, 1)
	c, err := config.Load(write(t, body))
	if err != nil {
		t.Fatal(err)
	}
	if g, _ := c.Grant("agent-secret"); len(g.ReadChats) != 2 || g.ReadChats[0] != "user:501" {
		t.Errorf("read_chats: %+v", g.ReadChats)
	}
	for name, token := range map[string]string{
		"read without a list": `"scopes": ["chats", "read"]}`,
		"a list without read": `"scopes": ["chats"], "read_chats": ["user:1"]}`,
		"an id that is no id": `"scopes": ["chats", "read"], "read_chats": ["alice"]}`,
	} {
		bad := strings.Replace(valid, `"scopes": ["chats"]}`, token, 1)
		if _, err := config.Load(write(t, bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

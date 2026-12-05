package config_test

import (
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/config"
)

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

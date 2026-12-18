package config

import (
	"strings"
	"testing"
)

func TestMeIsAcceptedOnChatLists(t *testing.T) {
	h := Hash("gmx_x")
	ok := `{"listen":"127.0.0.1:8787","database":"db","engine":"fixture","accounts":[{"tenant":"T1","id":"U1"}],
		"tokens":[{"name":"n","sha256":"` + h + `","tenant":"T1","accounts":["U1"],"scopes":["chats","read","send"],"read_chats":["me","user:1","@Friend_1"],"send_to":["me","@friend_1"]}]}`
	if _, err := Parse([]byte(ok), "/x/c.json"); err != nil {
		t.Fatal(err)
	}
	bad := `{"listen":"127.0.0.1:8787","database":"db","engine":"fixture","accounts":[{"tenant":"T1","id":"U1"}],
		"tokens":[{"name":"n","sha256":"` + h + `","tenant":"T1","accounts":["U1"],"scopes":["chats","read","send"],"read_chats":["me"],"read_except":["*"],"send_to":["*"]}]}`
	if _, err := Parse([]byte(bad), "/x/c.json"); err == nil {
		t.Error("every chat as an exception accepted")
	}
	worse := strings.Replace(ok, `"@friend_1"]`, `"friend"]`, 1)
	if _, err := Parse([]byte(worse), "/x/c.json"); err == nil {
		t.Error("a name without @ accepted")
	}
}

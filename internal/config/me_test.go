package config

import (
	"strings"
	"testing"
)

func TestMeIsAcceptedOnChatLists(t *testing.T) {
	h := Hash("gmx_x")
	ok := `{"listen":"127.0.0.1:8787","database":"db","engine":"fixture","accounts":[{"tenant":"T1","id":"U1"}],
		"tokens":[{"name":"n","sha256":"` + h + `","tenant":"T1","accounts":["U1"],"scopes":["chats","read"],"read_chats":["me","user:1","@Friend_1"]}]}`
	if _, err := Parse([]byte(ok), "/x/c.json"); err != nil {
		t.Fatal(err)
	}
	worse := strings.Replace(ok, `"@Friend_1"]`, `"friend"]`, 1)
	if _, err := Parse([]byte(worse), "/x/c.json"); err == nil {
		t.Error("a name without @ accepted")
	}
}

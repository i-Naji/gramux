package policy

import "testing"

// The chat with login codes opens only by its own name, and a block closes it
// again.
func TestEveryChatLeavesOutLoginCodes(t *testing.T) {
	for _, c := range []struct {
		list, blocks []string
		chat         string
		want         bool
	}{
		{[]string{Every}, nil, "user:5", true},
		{[]string{Every}, nil, LoginCodes, false},
		{[]string{Every, LoginCodes}, nil, LoginCodes, true},
		{[]string{LoginCodes}, nil, LoginCodes, true},
		{[]string{Every, LoginCodes}, []string{LoginCodes}, LoginCodes, false},
		{[]string{Every}, []string{"user:5"}, "user:5", false},
		{nil, nil, "user:5", false},
	} {
		g := Grant{ReadChats: c.list, ReadBlocks: c.blocks, SendTo: c.list, SendBlocks: c.blocks}
		if g.Readable(c.chat) != c.want || g.Sendable(c.chat) != c.want {
			t.Errorf("%v without %v takes %s: %v", c.list, c.blocks, c.chat, !c.want)
		}
	}
}

package access

import (
	"slices"
	"testing"

	"github.com/i-Naji/gramux/internal/config"
)

func TestAChangeKeepsWhatItDoesNotName(t *testing.T) {
	t0 := config.Token{Name: "a", Tenant: "home", Accounts: []string{"main"}, Scopes: []string{"chats", "read"},
		ReadChats: []string{"user:1"}, ExpiresAt: "2030-01-01T00:00:00Z", Approve: []string{"send"}}
	got, err := Change{ReadChats: []string{"user:2", "user:1"}, SendTo: []string{"me"}, Files: true}.Apply(t0)
	if err != nil {
		t.Fatal(err)
	}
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
	less, err := Change{DropSendTo: []string{"me"}, DropReadChats: []string{"user:1", "user:2"}}.Apply(got)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(less.Scopes, []string{"chats"}) || len(less.ReadChats) != 0 || len(less.SendTo) != 0 {
		t.Fatalf("after taking all: %+v", less)
	}
}

func TestAChangeRefusesWhatCannotBe(t *testing.T) {
	owner := Owner("owner", "home", []string{"main"}, "h")
	if _, err := (Change{ReadChats: []string{"me"}}).Apply(owner); err == nil {
		t.Error("changed the owner's access")
	}
	reader := config.Token{Name: "a", Scopes: []string{"chats"}}
	if _, err := (Change{Files: true}).Apply(reader); err == nil {
		t.Error("files without chats to read")
	}
	if _, err := (Change{SendExcept: []string{"user:1"}}).Apply(reader); err == nil {
		t.Error("an exception to sending for one that sends nowhere")
	}
	if _, err := (Change{ReadChats: []string{"not a chat"}}).Apply(reader); err == nil {
		t.Error("a chat that is no chat")
	}
	every, err := Change{ReadChats: []string{"*"}}.Apply(config.Token{Name: "a", Scopes: []string{"chats", "read"}, ReadChats: []string{"user:1"}})
	if err != nil || !slices.Equal(every.ReadChats, []string{"*"}) {
		t.Fatalf("every chat: %v %v", every.ReadChats, err)
	}
}

func TestAGrantDoesNotAddTheChatList(t *testing.T) {
	quiet := config.Token{Name: "a", Scopes: []string{"read"}, ReadChats: []string{"user:1"}}
	got, err := Change{ReadChats: []string{"user:2"}}.Apply(quiet)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(got.Scopes, "chats") {
		t.Fatalf("a grant of one chat gave the whole chat list: %v", got.Scopes)
	}
}

func TestTheLastChatTakesWhatDependsOnIt(t *testing.T) {
	busy := config.Token{Name: "a", Scopes: []string{"chats", "read", "mark", "organize", "files", "send", "delete"},
		ReadChats: []string{"user:1"}, SendTo: []string{"user:1"}}
	got, err := Change{DropReadChats: []string{"user:1"}, DropSendTo: []string{"user:1"}}.Apply(busy)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Scopes, []string{"chats"}) {
		t.Fatalf("scopes left: %v", got.Scopes)
	}
}

func TestTakingAChatFromEveryChatMakesItAnException(t *testing.T) {
	apply := func(c Change, tok config.Token) config.Token {
		t.Helper()
		got, err := c.Apply(tok)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	all := apply(Change{ReadChats: []string{"*"}, SendTo: []string{"*"}}, config.Token{Name: "a", Scopes: []string{"chats"}})
	less := apply(Change{DropReadChats: []string{"user:1"}, DropSendTo: []string{"@Bob_1"}, ReadExcept: []string{"user:2"}}, all)
	if !slices.Equal(less.ReadChats, []string{"*"}) || !slices.Equal(less.ReadExcept, []string{"user:2", "user:1"}) || !slices.Equal(less.SendExcept, []string{"@Bob_1"}) {
		t.Fatalf("%+v", less)
	}
	// The same again changes nothing, also in other capitals.
	if again := apply(Change{DropReadChats: []string{"user:1"}, DropSendTo: []string{"@bob_1"}}, less); !Same(again, less) {
		t.Errorf("again: %+v", again)
	}
	// Giving the chat back ends the exception; every chat again does not.
	if back := apply(Change{ReadChats: []string{"user:1"}, SendTo: []string{"*"}}, less); !slices.Equal(back.ReadExcept, []string{"user:2"}) ||
		!slices.Equal(back.ReadChats, []string{"*"}) || !slices.Equal(back.SendExcept, []string{"@Bob_1"}) {
		t.Errorf("given back: %+v", back)
	}
	// A folder may hold the chat as well.
	work := config.Token{Name: "a", Scopes: []string{"read"}, ReadChats: []string{"folder:Work", "user:1"}}
	if got := apply(Change{DropReadChats: []string{"user:1"}}, work); !slices.Equal(got.ReadChats, []string{"folder:Work"}) || !slices.Equal(got.ReadExcept, []string{"user:1"}) {
		t.Errorf("from a folder: %+v", got)
	}
	// No list, no exceptions.
	if got := apply(Change{DropReadChats: []string{"*"}}, less); len(got.ReadChats)+len(got.ReadExcept) != 0 || slices.Contains(got.Scopes, "read") {
		t.Errorf("all taken away: %+v", got)
	}
}

func TestNamesAreTakenAwayInAnyCapitals(t *testing.T) {
	tok := config.Token{Name: "a", Scopes: []string{"chats", "read"}, ReadChats: []string{"@Alice_1", "folder:Work"}}
	got, err := Change{ReadChats: []string{"@alice_1"}}.Apply(tok)
	if err != nil || !slices.Equal(got.ReadChats, tok.ReadChats) {
		t.Fatalf("one name twice: %v %v", got.ReadChats, err)
	}
	if got, err = (Change{DropReadChats: []string{"@ALICE_1", "folder:work"}}).Apply(tok); err != nil || len(got.ReadChats) != 0 {
		t.Fatalf("left: %v %v", got.ReadChats, err)
	}
}

func TestAChatThatIsOnNoListIsNamed(t *testing.T) {
	tok := config.Token{Name: "a", Scopes: []string{"read"}, ReadChats: []string{"user:1", "@bob_1"}}
	c := Change{DropReadChats: []string{"user:1", "user:9"}}
	if got := c.Unlisted(tok); !slices.Equal(got, []string{"user:9"}) {
		t.Errorf("%v", got)
	}
	tok.ReadChats = []string{"*"}
	if got := c.Unlisted(tok); len(got) != 0 {
		t.Errorf("every chat has it: %v", got)
	}
}

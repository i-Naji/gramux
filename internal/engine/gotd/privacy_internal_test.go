package gotd

import (
	"slices"
	"testing"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
)

func TestAPrivacyChangeKeepsWhatItDoesNotName(t *testing.T) {
	current := parseRules([]tg.PrivacyRuleClass{
		&tg.PrivacyValueAllowUsers{Users: []int64{1, 2}},
		&tg.PrivacyValueDisallowChatParticipants{Chats: []int64{9}},
		&tg.PrivacyValueAllowCloseFriends{},
		&tg.PrivacyValueAllowContacts{},
	})
	if current.base != "contacts" || len(current.kept) != 1 {
		t.Fatalf("parsed: %+v", current)
	}
	next, err := applyPrivacy(current, engine.AdminOp{Allow: []string{"user:3"}, Disallow: []string{"user:2"}, Clear: []string{"channel:9"}})
	if err != nil {
		t.Fatal(err)
	}
	if next.base != "contacts" || !slices.Equal(next.allowUsers, []int64{1, 3}) || !slices.Equal(next.denyUsers, []int64{2}) ||
		len(next.denyChats) != 0 || len(next.kept) != 1 {
		t.Errorf("after the diff: %+v", next)
	}
	if next, _ := applyPrivacy(current, engine.AdminOp{Value: "nobody"}); next.base != "nobody" || len(next.allowUsers) != 2 {
		t.Errorf("a new base keeps the exceptions: %+v", next)
	}
	if _, err := applyPrivacy(current, engine.AdminOp{Allow: []string{"bob"}}); err == nil {
		t.Error("a bad id accepted")
	}
}

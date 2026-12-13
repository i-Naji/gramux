package gotd_test

import (
	"errors"
	"testing"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
)

func TestContactsAreListedByName(t *testing.T) {
	l, _ := listedLane(t)
	list, err := l.Engine.Contacts(ctx, t1)
	if err != nil || len(list) != 2 {
		t.Fatalf("contacts: %+v %v", list, err)
	}
	byID := map[string]engine.Contact{}
	for _, c := range list {
		byID[c.ID] = c
	}
	if a := byID["user:501"]; a.Name != "Alice" || a.Username != "alice" || !a.Mutual {
		t.Errorf("Alice: %+v", a)
	}
	if c := byID["user:503"]; c.Name != "Carol" || c.Mutual {
		t.Errorf("Carol: %+v", c)
	}
}

func TestChatsAreFoundByName(t *testing.T) {
	l, _ := listedLane(t)
	found, err := l.Engine.FindChats(ctx, t1, "ali", 10)
	if err != nil || len(found) != 1 || found[0].ID != "user:501" || !found[0].InList || found[0].Kind != "user" {
		t.Fatalf("ali: %+v %v", found, err)
	}
	public, err := l.Engine.FindChats(ctx, t1, "a_chan", 10)
	if err != nil || len(public) != 1 || public[0].Username != "a_channel" || public[0].InList || public[0].Kind != "channel" {
		t.Fatalf("a_chan: %+v %v", public, err)
	}
	if few, err := l.Engine.FindChats(ctx, t1, "e", 2); err != nil || len(few) != 2 {
		t.Errorf("a limit of 2: %+v %v", few, err)
	}
}

func TestANameIsResolved(t *testing.T) {
	l, _ := listedLane(t)
	for name, want := range map[string]engine.Found{
		"@alice":      {ID: "user:501", Kind: "user", Title: "Alice", Username: "alice", InList: true},
		"weather_bot": {ID: "user:801", Kind: "bot", Title: "Weather", Username: "weather_bot", InList: true},
		"a_channel":   {Kind: "channel", Username: "a_channel"},
	} {
		got, err := l.Engine.ResolveName(ctx, t1, name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if want.ID == "" {
			want.ID, want.Title = got.ID, got.Title
		}
		if got != want {
			t.Errorf("%s: %+v, want %+v", name, got, want)
		}
	}
	if _, err := l.Engine.ResolveName(ctx, t1, "nobody_here"); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a name no one has: %v", err)
	}
}

// A public channel found by name can be read afterwards: the search kept
// how to address it.
func TestAPublicChannelFoundByNameCanBeRead(t *testing.T) {
	for name, find := range map[string]func(l *script.Lane) (string, error){
		"chat_find": func(l *script.Lane) (string, error) {
			found, err := l.Engine.FindChats(ctx, t1, "a_chan", 10)
			if err != nil || len(found) != 1 {
				return "", err
			}
			return found[0].ID, nil
		},
		"username_resolve": func(l *script.Lane) (string, error) {
			found, err := l.Engine.ResolveName(ctx, t1, "a_channel")
			return found.ID, err
		},
	} {
		l, _ := listedLane(t)
		id, err := find(l)
		if err != nil || id == "" {
			t.Fatalf("%s: %q %v", name, id, err)
		}
		if _, err := shown(l.Engine.ChatHistory(ctx, t1, id, engine.HistoryQuery{Limit: 5})); err != nil {
			t.Errorf("%s, then reading %s: %v", name, id, err)
		}
	}
}

// Telegram tells with each group or channel found how many members it has.
func TestWhatIsFoundHasItsMembers(t *testing.T) {
	l, srv := listedLane(t)
	news := channel(900, "VPN news", "vpn_news", true)
	news.SetParticipantsCount(16276)
	script.Answer(srv, func(*tg.ContactsSearchRequest) (*tg.ContactsFound, error) {
		return &tg.ContactsFound{Results: []tg.PeerClass{&tg.PeerChannel{ChannelID: 900}, &tg.PeerUser{UserID: 501}, &tg.PeerChat{ChatID: 601}},
			Chats: []tg.ChatClass{news, &tg.Chat{ID: 601, Title: "Family", ParticipantsCount: 4, Photo: &tg.ChatPhotoEmpty{}}},
			Users: []tg.UserClass{person(501, "Alice")}}, nil
	})
	got, err := l.Engine.FindChats(ctx, t1, "vpn", 10)
	if err != nil || len(got) != 3 || got[0].Members != 16276 || got[1].Members != 0 || got[2].Members != 4 {
		t.Errorf("found: %+v %v", got, err)
	}
	script.Answer(srv, func(*tg.ContactsResolveUsernameRequest) (*tg.ContactsResolvedPeer, error) {
		return &tg.ContactsResolvedPeer{Peer: &tg.PeerChannel{ChannelID: 900}, Chats: []tg.ChatClass{news}}, nil
	})
	if one, err := l.Engine.ResolveName(ctx, t1, "vpn_news"); err != nil || one.Members != 16276 {
		t.Errorf("resolved: %+v %v", one, err)
	}
}

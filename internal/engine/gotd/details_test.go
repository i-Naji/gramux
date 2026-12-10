package gotd_test

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/gotd/td/tg"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
)

func TestAPersonIsDescribed(t *testing.T) {
	l, srv := listedLane(t)
	alice := person(501, "Alice")
	alice.Contact = true
	alice.SetUsername("alice")
	alice.SetPhone("15550000501")
	script.Answer(srv, func(req *tg.UsersGetFullUserRequest) (*tg.UsersUserFull, error) {
		if in, ok := req.ID.(*tg.InputUser); !ok || in.UserID != 501 || in.AccessHash != 501*7+3 {
			t.Errorf("asked about %+v", req.ID)
		}
		full := tg.UserFull{ID: 501, Blocked: true, CommonChatsCount: 4}
		full.SetAbout("Gardener")
		full.SetPinnedMsgID(77)
		return &tg.UsersUserFull{FullUser: full, Users: []tg.UserClass{alice}}, nil
	})
	for _, c := range []struct {
		status tg.UserStatusClass
		seen   string
		at     time.Time
	}{
		{&tg.UserStatusOnline{Expires: 2000}, engine.SeenOnline, time.Time{}},
		{&tg.UserStatusOffline{WasOnline: 1700}, engine.SeenAt, time.Unix(1700, 0).UTC()},
		{&tg.UserStatusRecently{}, engine.SeenRecent, time.Time{}},
		{&tg.UserStatusLastWeek{}, engine.SeenInWeek, time.Time{}},
		{&tg.UserStatusLastMonth{}, engine.SeenInMonth, time.Time{}},
		{&tg.UserStatusEmpty{}, engine.SeenLongAgo, time.Time{}},
	} {
		alice.SetStatus(c.status)
		got, err := l.Engine.ChatInfo(ctx, t1, "user:501")
		want := engine.ChatInfo{ID: "user:501", Kind: "user", Title: "Alice", Username: "alice", About: "Gardener", PinnedID: 77,
			LastSeen: c.seen, LastSeenAt: c.at, CommonChats: 4, Contact: true, Blocked: true}
		if err != nil || got != want {
			t.Errorf("%T: %+v %v\nwant %+v", c.status, got, err, want)
		}
	}
}

func TestAGroupAndAChannelAreDescribed(t *testing.T) {
	l, srv := listedLane(t)
	script.Answer(srv, func(req *tg.ChannelsGetFullChannelRequest) (*tg.MessagesChatFull, error) {
		if in, ok := req.Channel.(*tg.InputChannel); !ok || in.ChannelID != 702 {
			t.Errorf("asked about %+v", req.Channel)
		}
		full := &tg.ChannelFull{ID: 702, About: "All of it", ChatPhoto: &tg.PhotoEmpty{}}
		full.SetParticipantsCount(5000)
		full.SetOnlineCount(30)
		full.SetLinkedChatID(790)
		full.SetSlowmodeSeconds(10)
		full.SetPinnedMsgID(5)
		news := channel(702, "Old news", "old_news", true)
		news.Verified, news.Scam, news.Forum = true, true, true
		return &tg.MessagesChatFull{FullChat: full, Chats: []tg.ChatClass{news, channel(790, "Chat", "", false)}}, nil
	})
	got, err := l.Engine.ChatInfo(ctx, t1, "channel:702")
	want := engine.ChatInfo{ID: "channel:702", Kind: "channel", Title: "Old news", Username: "old_news", About: "All of it", Verified: true,
		Warning: "scam", PinnedID: 5, Members: 5000, Online: 30, LinkedChat: "channel:790", Forum: true, SlowMode: 10}
	if err != nil || got != want {
		t.Errorf("channel: %+v %v", got, err)
	}
	// A basic group is asked about by its own request: the other one does
	// not know it.
	script.Answer(srv, func(req *tg.MessagesGetFullChatRequest) (*tg.MessagesChatFull, error) {
		full := &tg.ChatFull{ID: req.ChatID, About: "Us", Participants: &tg.ChatParticipants{ChatID: req.ChatID}}
		return &tg.MessagesChatFull{FullChat: full, Chats: []tg.ChatClass{&tg.Chat{ID: req.ChatID, Title: "Family", ParticipantsCount: 4, Photo: &tg.ChatPhotoEmpty{}}}}, nil
	})
	got, err = l.Engine.ChatInfo(ctx, t1, "chat:601")
	if want := (engine.ChatInfo{ID: "chat:601", Kind: "group", Title: "Family", About: "Us", Members: 4}); err != nil || got != want {
		t.Errorf("group: %+v %v", got, err)
	}
}

func TestProfilePhotosAreListedAndFetched(t *testing.T) {
	l, srv := listedLane(t)
	data := bytes.Repeat([]byte("p"), 900)
	ref, old := srv.KeepPhoto(31, data), srv.KeepPhoto(32, []byte("old photo"))
	script.Answer(srv, func(req *tg.PhotosGetUserPhotosRequest) (*tg.PhotosPhotosSlice, error) {
		if in, ok := req.UserID.(*tg.InputUser); !ok || in.UserID != 501 {
			t.Errorf("asked about %+v", req.UserID)
		}
		switch {
		case req.Offset == -1 && req.MaxID == 32 && req.Limit == 1: // an old one, by its id
			return &tg.PhotosPhotosSlice{Count: 900, Photos: []tg.PhotoClass{old}}, nil
		case req.Offset == -1 && req.MaxID == 45: // gone: Telegram shows the nearest
			return &tg.PhotosPhotosSlice{Count: 9, Photos: []tg.PhotoClass{ref}}, nil
		case req.Offset == -1 && req.MaxID == 31:
			// As seen live: the newest photo is not found by its id.
			return &tg.PhotosPhotosSlice{Count: 9}, nil
		case req.Offset == -1:
			return &tg.PhotosPhotosSlice{Count: 9}, nil
		case req.Offset != 0 || req.MaxID != 0 || (req.Limit != 5 && req.Limit != 100):
			t.Errorf("listed with %+v", req)
		}
		return &tg.PhotosPhotosSlice{Count: 9, Photos: []tg.PhotoClass{ref, &tg.PhotoEmpty{ID: 2}}}, nil
	})
	photos, total, err := l.Engine.ProfilePhotos(ctx, t1, "user:501", 5)
	if err != nil || total != 9 || len(photos) != 1 || photos[0].ID != "31" || photos[0].Date.IsZero() {
		t.Fatalf("photos: %+v of %d, %v", photos, total, err)
	}
	var out bytes.Buffer
	info, err := l.Engine.DownloadProfilePhoto(ctx, t1, "user:501", "31", 5000, &out)
	if err != nil || !bytes.Equal(out.Bytes(), data) || info.MimeType != "image/jpeg" || info.Size != 900 {
		t.Errorf("fetched %d bytes: %+v %v", out.Len(), info, err)
	}
	out.Reset()
	if _, err := l.Engine.DownloadProfilePhoto(ctx, t1, "user:501", "32", 5000, &out); err != nil || out.String() != "old photo" {
		t.Errorf("one past the newest hundred: %q %v", out.String(), err)
	}
	parts := srv.Calls()["get_file"]
	if _, err := l.Engine.DownloadProfilePhoto(ctx, t1, "user:501", "31", 100, &out); !errors.Is(err, engine.ErrTooLarge) || srv.Calls()["get_file"] != parts {
		t.Errorf("past the limit: %v after %d parts", err, srv.Calls()["get_file"]-parts)
	}
	for _, id := range []string{"44", "45", "x"} {
		if _, err := l.Engine.DownloadProfilePhoto(ctx, t1, "user:501", id, 5000, &out); !errors.Is(err, engine.ErrNotFound) {
			t.Errorf("photo %s: %v", id, err)
		}
	}
	if _, _, err := l.Engine.ProfilePhotos(ctx, t1, "chat:601", 5); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("the profile photos of a group: %v", err)
	}
}

func TestCommonChatsAreListed(t *testing.T) {
	l, srv := listedLane(t)
	script.Answer(srv, func(req *tg.MessagesGetCommonChatsRequest) (*tg.MessagesChats, error) {
		if in, ok := req.UserID.(*tg.InputUser); !ok || in.UserID != 501 || req.MaxID != 601 || req.Limit != 20 {
			t.Errorf("asked for %+v", req)
		}
		return &tg.MessagesChats{Chats: []tg.ChatClass{channel(701, "Big group", "", false), channel(795, "Elsewhere", "elsewhere", false)}}, nil
	})
	got, err := l.Engine.CommonChats(ctx, t1, "user:501", "chat:601", 20)
	want := []engine.Found{{ID: "channel:701", Kind: "supergroup", Title: "Big group", InList: true},
		{ID: "channel:795", Kind: "supergroup", Title: "Elsewhere", Username: "elsewhere"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("common chats: %+v %v", got, err)
	}
	if _, err := l.Engine.CommonChats(ctx, t1, "channel:701", "", 20); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("chats in common with a group: %v", err)
	}
}

// Who read a message is a private matter: what Telegram keeps to itself is
// an answer, not a failure.
func TestWhoReadAMessage(t *testing.T) {
	l, srv := listedLane(t)
	var refuse error
	script.Answer(srv, func(req *tg.MessagesGetOutboxReadDateRequest) (*tg.OutboxReadDate, error) {
		if req.MsgID != 5 {
			t.Errorf("asked about %d", req.MsgID)
		}
		return &tg.OutboxReadDate{Date: 1900}, refuse
	})
	got, err := l.Engine.Readers(ctx, t1, "user:501", 5)
	if want := (engine.Readers{State: engine.ReadByOther, ReadAt: time.Unix(1900, 0).UTC()}); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("a private chat: %+v %v", got, err)
	}
	script.Answer(srv, func(req *tg.MessagesGetMessageReadParticipantsRequest) (*tg.ReadParticipantDateVector, error) {
		return &tg.ReadParticipantDateVector{Elems: []tg.ReadParticipantDate{{UserID: 502, Date: 1901}, {UserID: 999, Date: 1902}}}, refuse
	})
	got, err = l.Engine.Readers(ctx, t1, "chat:601", 5)
	want := engine.Readers{State: engine.ReadByOther, People: []engine.Person{
		{ID: "user:502", Name: "Bob", Date: time.Unix(1901, 0).UTC()}, {ID: "user:999", Date: time.Unix(1902, 0).UTC()}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("a group: %+v %v", got, err)
	}
	for _, c := range []struct{ chat, telegram, state string }{
		{"user:501", "MESSAGE_NOT_READ_YET", engine.NotReadYet},
		{"user:501", "USER_PRIVACY_RESTRICTED", engine.ReadHidden},
		{"user:501", "YOUR_PRIVACY_RESTRICTED", engine.ReadHidden},
		{"user:501", "MESSAGE_TOO_OLD", engine.ReadTooOld},
		{"chat:601", "MSG_TOO_OLD", engine.ReadTooOld},
		{"channel:701", "CHAT_TOO_BIG", engine.ReadTooMany},
		{"channel:702", "BROADCAST_FORBIDDEN", engine.ReadNotShown},
		{"channel:702", "PEER_ID_INVALID", engine.ReadNotShown},
	} {
		refuse = script.Refusal(400, c.telegram)
		if got, err := l.Engine.Readers(ctx, t1, c.chat, 5); err != nil || got.State != c.state {
			t.Errorf("%s: %+v %v, want %s", c.telegram, got, err, c.state)
		}
	}
	refuse = script.Refusal(400, "MESSAGE_ID_INVALID")
	if _, err := l.Engine.Readers(ctx, t1, "user:501", 5); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a message that is not there: %v", err)
	}
	refuse = nil
	script.Answer(srv, func(*tg.MessagesGetMessageReadParticipantsRequest) (*tg.ReadParticipantDateVector, error) {
		return &tg.ReadParticipantDateVector{}, nil
	})
	if got, err := l.Engine.Readers(ctx, t1, "chat:601", 5); err != nil || got.State != engine.NotReadYet {
		t.Errorf("read by no one: %+v %v", got, err)
	}
}

func TestWhoReactedToAMessage(t *testing.T) {
	l, srv := listedLane(t)
	script.Answer(srv, func(req *tg.MessagesGetMessageReactionsListRequest) (*tg.MessagesMessageReactionsList, error) {
		if off, _ := req.GetOffset(); req.ID != 12 || req.Limit != 50 || off != "from-here" {
			t.Errorf("asked for %+v", req)
		}
		res := &tg.MessagesMessageReactionsList{Count: 3, Users: []tg.UserClass{person(501, "Alice")},
			Chats: []tg.ChatClass{channel(702, "Old news", "", true)},
			Reactions: []tg.MessagePeerReaction{
				{PeerID: &tg.PeerUser{UserID: 501}, Date: 1800, Reaction: &tg.ReactionEmoji{Emoticon: "👍"}},
				{PeerID: &tg.PeerChannel{ChannelID: 702}, Date: 1801, Reaction: &tg.ReactionCustomEmoji{DocumentID: 7}},
				{PeerID: &tg.PeerUser{UserID: 998}, Date: 1802, Reaction: &tg.ReactionPaid{}},
			}}
		res.SetNextOffset("go-on")
		return res, nil
	})
	got, err := l.Engine.Reactions(ctx, t1, "chat:601", 12, "from-here", 50)
	want := engine.ReactionPage{Count: 3, Next: "go-on", People: []engine.Person{
		{ID: "user:501", Name: "Alice", Date: time.Unix(1800, 0).UTC(), Reaction: "👍"},
		{ID: "channel:702", Name: "Old news", Date: time.Unix(1801, 0).UTC(), Reaction: "custom:7"},
		{ID: "user:998", Date: time.Unix(1802, 0).UTC(), Reaction: "paid"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("reactions: %+v %v", got, err)
	}
	script.Answer(srv, func(*tg.MessagesGetMessageReactionsListRequest) (*tg.MessagesMessageReactionsList, error) {
		return nil, script.Refusal(403, "BROADCAST_FORBIDDEN")
	})
	if _, err := l.Engine.Reactions(ctx, t1, "channel:702", 12, "", 50); !errors.Is(err, engine.ErrDenied) {
		t.Errorf("a channel's reactions: %v", err)
	}
}

// Looking at unseen mentions and reactions leaves them unseen. Clearing
// them goes on until Telegram has no more to clear.
func TestUnseenMentionsAndReactions(t *testing.T) {
	l, srv := listedLane(t)
	script.Answer(srv, func(req *tg.MessagesGetUnreadMentionsRequest) (*tg.MessagesMessages, error) {
		if req.Limit != 10 {
			t.Errorf("asked for %+v", req)
		}
		return &tg.MessagesMessages{Messages: []tg.MessageClass{post(701, 33, 501, "@me look")}, Users: []tg.UserClass{person(501, "Alice")}}, nil
	})
	script.Answer(srv, func(req *tg.MessagesGetUnreadReactionsRequest) (*tg.MessagesMessages, error) {
		return &tg.MessagesMessages{Messages: []tg.MessageClass{post(701, 34, 501, "mine")}}, nil
	})
	for what, want := range map[string]int{engine.UnseenMentions: 33, engine.UnseenReactions: 34} {
		if got, err := l.Engine.Unseen(ctx, t1, "channel:701", what, 10); err != nil || len(got) != 1 || got[0].ID != want {
			t.Errorf("%s: %+v %v", what, got, err)
		}
	}
	left := map[string]int{"mentions": 3, "reactions": 2}
	clear := func(what string) *tg.MessagesAffectedHistory {
		left[what]--
		return &tg.MessagesAffectedHistory{Offset: left[what]}
	}
	script.Answer(srv, func(*tg.MessagesReadMentionsRequest) (*tg.MessagesAffectedHistory, error) {
		return clear("mentions"), nil
	})
	script.Answer(srv, func(*tg.MessagesReadReactionsRequest) (*tg.MessagesAffectedHistory, error) {
		return clear("reactions"), nil
	})
	for what := range left {
		if err := l.Engine.ClearUnseen(ctx, t1, "channel:701", what); err != nil || left[what] != 0 {
			t.Errorf("clearing %s left %d: %v", what, left[what], err)
		}
	}
}

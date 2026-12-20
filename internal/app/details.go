package app

import (
	"context"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// Pages of the lists below.
const (
	DefaultTopics    = 50
	DefaultPhotos    = 20
	DefaultReactions = 50
	DefaultUnseen    = 30
	MaxPage          = 100
)

// page checks and bounds the size of a page.
func page(limit, byDefault int) (int, error) {
	if limit < 0 {
		return 0, bad("limit", "must not be negative")
	}
	return size(limit, byDefault, MaxPage), nil
}

// cursorErr names the field of a cursor the engine did not give.
func cursorErr(err error) error {
	if errors.Is(err, engine.ErrUnknownCursor) {
		return bad("cursor", "is not a cursor this service gave")
	}
	return err
}

// ThreadView is a page of the answers to a message, oldest first. Chat is
// where they are: for the comments under a channel's post, the channel's
// discussion group.
type ThreadView struct {
	ChatView
	Count int `json:"count"`
}

// notListed refuses comments whose group is not on the read list. They are
// messages of that group, whichever channel they were asked through.
type notListed struct{ chat string }

func (e *notListed) Error() string {
	return "the comments are messages of " + e.chat + ", the channel's discussion group, which is not on this token's read list"
}

func (e *notListed) Unwrap() error { return policy.ErrForbidden }

// ThreadRead reads the comments under a post, or the messages of a topic,
// of a chat of the read list. The group that comments are in has to be on the
// list too.
func (s *Service) ThreadRead(ctx context.Context, g policy.Grant, account, chat string, rootID int, q HistoryQuery) (view ThreadView, err error) {
	c, err := s.enter("thread read", g, account, chat)
	defer func() { c.done(err, "chat", chat, "root", rootID, "messages", len(view.Messages)) }()
	if err != nil {
		return ThreadView{}, err
	}
	if rootID <= 0 {
		return ThreadView{}, bad("message_id", "is required")
	}
	asked, err := q.ask()
	if err != nil {
		return ThreadView{}, err
	}
	t, err := s.Chats.Thread(ctx, c.a, chat, rootID, asked)
	if err != nil {
		return ThreadView{}, err
	}
	if !c.g.Readable(t.Chat) {
		return ThreadView{}, &notListed{t.Chat}
	}
	return ThreadView{ChatView: chatView(t.Chat, t.Messages), Count: t.Count}, nil
}

// TopicQuery selects the topics of a forum.
type TopicQuery struct {
	Text   string `json:"q,omitempty"`
	Cursor string `json:"cursor,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// TopicList lists the topics of a forum of the read list.
func (s *Service) TopicList(ctx context.Context, g policy.Grant, account, chat string, q TopicQuery) (view engine.TopicPage, err error) {
	c, err := s.enter("topics", g, account, chat)
	defer func() { c.done(err, "chat", chat, "topics", len(view.Topics)) }()
	if err != nil {
		return engine.TopicPage{}, err
	}
	limit, err := page(q.Limit, DefaultTopics)
	if err != nil {
		return engine.TopicPage{}, err
	}
	if len([]rune(q.Text)) > maxFindText {
		return engine.TopicPage{}, bad("q", "is longer than %d characters", maxFindText)
	}
	view, err = s.Chats.Topics(ctx, c.a, chat, q.Text, q.Cursor, limit)
	return view, cursorErr(err)
}

// ChatInfo says what a person or chat of the read list tells about itself.
func (s *Service) ChatInfo(ctx context.Context, g policy.Grant, account, chat string) (info engine.ChatInfo, err error) {
	c, err := s.enter("chat info", g, account, chat)
	defer func() { c.done(err, "chat", chat) }()
	if err != nil {
		return engine.ChatInfo{}, err
	}
	return s.Chats.ChatInfo(ctx, c.a, chat)
}

// PhotosQuery selects profile photos.
type PhotosQuery struct {
	Limit int `json:"limit,omitempty"`
}

// PhotosView is a person's newest profile photos and how many there are.
type PhotosView struct {
	Photos []engine.ProfilePhoto `json:"photos"`
	Count  int                   `json:"count"`
}

// ProfilePhotos lists the profile photos of a person of the read list.
func (s *Service) ProfilePhotos(ctx context.Context, g policy.Grant, account, chat string, q PhotosQuery) (view PhotosView, err error) {
	c, err := s.enter("profile photos", g, account, chat)
	defer func() { c.done(err, "chat", chat, "photos", len(view.Photos)) }()
	if err != nil {
		return PhotosView{}, err
	}
	limit, err := page(q.Limit, DefaultPhotos)
	if err != nil {
		return PhotosView{}, err
	}
	view.Photos, view.Count, err = s.Chats.ProfilePhotos(ctx, c.a, chat, limit)
	return view, err
}

var photoID = regexp.MustCompile(`^-?[0-9]{1,19}$`)

// SaveProfilePhoto saves one of them to the files folder.
func (s *Service) SaveProfilePhoto(ctx context.Context, g policy.Grant, account, chat, photo string) (saved SavedFile, err error) {
	c, err := s.enter("profile photo download", g, account, chat)
	defer func() { c.done(err, "chat", chat, "bytes", saved.Size) }()
	if err != nil {
		return SavedFile{}, err
	}
	if !photoID.MatchString(photo) {
		return SavedFile{}, bad("photo", "is an id from the list of profile photos")
	}
	if s.FilesDir == "" {
		return SavedFile{}, ErrUnsupported
	}
	most, err := s.fileLimit(ctx, c.a, false)
	if err != nil {
		return SavedFile{}, err
	}
	if _, err := s.gate(ctx, c, nil, ""); err != nil {
		return SavedFile{}, err
	}
	saved.Path, saved.SendPath, saved.Size, err = s.saveAs(ctx, c.a, chat, func(w *os.File) (string, error) {
		info, err := s.Chats.DownloadProfilePhoto(ctx, c.a, chat, photo, most, w)
		saved.FileInfo = info
		return fileName(chat, "profile-"+photo, info.Name), err
	})
	if err != nil {
		return SavedFile{}, err
	}
	return saved, nil
}

// CommonQuery selects the chats the account shares with a person. After is
// the last one of the page before.
type CommonQuery struct {
	After string `json:"after,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// CommonChats lists the groups a person of the read list and the account
// are both in. It names chats of the account, so it needs the chats scope
// too.
func (s *Service) CommonChats(ctx context.Context, g policy.Grant, account, chat string, q CommonQuery) (view FoundView, err error) {
	c, err := s.enter("common chats", g, account, chat)
	defer func() { c.done(err, "chat", chat, "found", len(view.Chats)) }()
	if err != nil {
		return FoundView{}, err
	}
	if !g.Can(policy.ScopeChats) {
		return FoundView{}, policy.ErrForbidden
	}
	limit, err := page(q.Limit, DefaultFound)
	if err != nil {
		return FoundView{}, err
	}
	if q.After != "" && !chatID.MatchString(q.After) {
		return FoundView{}, bad("after", "is the id of a chat of the page before")
	}
	view.Chats, err = s.Chats.CommonChats(ctx, c.a, chat, q.After, limit)
	return view, err
}

// MessageReaders says whether a message the account sent was read, and by
// whom in a small group, as far as Telegram tells.
func (s *Service) MessageReaders(ctx context.Context, g policy.Grant, account, chat string, msgID int) (res engine.Readers, err error) {
	c, err := s.enter("message readers", g, account, chat)
	defer func() { c.done(err, "chat", chat, "message", msgID, "state", res.State) }()
	if err != nil {
		return engine.Readers{}, err
	}
	if msgID <= 0 {
		return engine.Readers{}, bad("message_id", "is required")
	}
	return s.Chats.Readers(ctx, c.a, chat, msgID)
}

// ReactionsQuery selects who reacted to a message.
type ReactionsQuery struct {
	Cursor string `json:"cursor,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// MessageReactions lists who reacted to a message of a chat of the read
// list, and how.
func (s *Service) MessageReactions(ctx context.Context, g policy.Grant, account, chat string, msgID int, q ReactionsQuery) (view engine.ReactionPage, err error) {
	c, err := s.enter("message reactions", g, account, chat)
	defer func() { c.done(err, "chat", chat, "message", msgID, "people", len(view.People)) }()
	if err != nil {
		return engine.ReactionPage{}, err
	}
	if msgID <= 0 {
		return engine.ReactionPage{}, bad("message_id", "is required")
	}
	limit, err := page(q.Limit, DefaultReactions)
	if err != nil {
		return engine.ReactionPage{}, err
	}
	return s.Chats.Reactions(ctx, c.a, chat, msgID, q.Cursor, limit)
}

// UnseenQuery selects what the account has not seen in a chat: "mentions"
// of it, or "reactions" to its messages.
type UnseenQuery struct {
	What  string `json:"what"`
	Limit int    `json:"limit,omitempty"`
}

// UnseenList returns the messages with unseen mentions or reactions of a
// chat of the read list, newest first. They stay unseen.
func (s *Service) UnseenList(ctx context.Context, g policy.Grant, account, chat string, q UnseenQuery) (view ChatView, err error) {
	c, err := s.enter("unseen", g, account, chat)
	defer func() { c.done(err, "chat", chat, "what", q.What, "messages", len(view.Messages)) }()
	if err != nil {
		return ChatView{}, err
	}
	if q.What != engine.UnseenMentions && q.What != engine.UnseenReactions {
		return ChatView{}, bad("what", "is mentions or reactions")
	}
	limit, err := page(q.Limit, DefaultUnseen)
	if err != nil {
		return ChatView{}, err
	}
	ms, err := s.Chats.Unseen(ctx, c.a, chat, q.What, limit)
	if err != nil {
		return ChatView{}, err
	}
	return ChatView{Chat: chat, Messages: chatMessages(ms)}, nil
}

// PostQuery selects posts of public channels by hashtag.
type PostQuery struct {
	Hashtag string `json:"hashtag"`
	Cursor  string `json:"cursor,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

var hashtag = regexp.MustCompile(`^[\p{L}\p{N}_]{1,64}$`)

// PostSearch finds posts of any public channel that carry a hashtag. No
// list names those channels, so it is for a grant that may research any
// channel and see what posts say.
func (s *Service) PostSearch(ctx context.Context, g policy.Grant, account string, q PostQuery) (view GlobalView, err error) {
	c, err := s.enter("post search", g, account, "")
	defer func() { c.done(err, "found", len(view.Messages)) }()
	if err != nil {
		return GlobalView{}, err
	}
	if !g.Can(policy.ScopeEvidence) || len(g.Sources) > 0 {
		return GlobalView{}, policy.ErrForbidden
	}
	tag := strings.TrimPrefix(q.Hashtag, "#")
	if !hashtag.MatchString(tag) {
		return GlobalView{}, bad("hashtag", "is one word of letters, digits or _, with or without #")
	}
	limit, err := page(q.Limit, HistoryPage)
	if err != nil {
		return GlobalView{}, err
	}
	// A block that nobody can tell could be of any channel.
	blocks, all := s.chatsOf(c.a, g.ReadBlocks)
	if !all {
		return GlobalView{}, policy.ErrForbidden
	}
	found, err := s.Chats.SearchPosts(ctx, c.a, tag, q.Cursor, limit)
	if err != nil {
		return GlobalView{}, cursorErr(err)
	}
	open := slices.DeleteFunc(found.Messages, func(m engine.FoundMessage) bool { return slices.Contains(blocks, m.Chat) })
	return GlobalView{Messages: open, Next: found.Next}, nil
}

// SavedQuery selects the parts of Saved Messages.
type SavedQuery struct {
	Cursor string `json:"cursor,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// SavedList lists the parts of the account's Saved Messages, by the chat
// each was saved from. chat is the account's chat with itself.
func (s *Service) SavedList(ctx context.Context, g policy.Grant, account, chat string, q SavedQuery) (view engine.SavedPage, err error) {
	c, err := s.enter("saved chats", g, account, chat)
	defer func() { c.done(err, "chats", len(view.Chats)) }()
	if err != nil {
		return engine.SavedPage{}, err
	}
	limit, err := page(q.Limit, DefaultTopics)
	if err != nil {
		return engine.SavedPage{}, err
	}
	view, err = s.Chats.SavedChats(ctx, c.a, chat, q.Cursor, limit)
	return view, cursorErr(err)
}

// SavedRead reads what was saved from one chat, oldest first.
func (s *Service) SavedRead(ctx context.Context, g policy.Grant, account, chat, from string, q HistoryQuery) (view ChatView, err error) {
	c, err := s.enter("saved read", g, account, chat)
	defer func() { c.done(err, "from", from, "messages", len(view.Messages)) }()
	if err != nil {
		return ChatView{}, err
	}
	if !chatID.MatchString(from) {
		return ChatView{}, bad("from", "is an id from the list of saved chats, such as channel:123")
	}
	asked, err := q.ask()
	if err != nil {
		return ChatView{}, err
	}
	ms, err := s.Chats.SavedHistory(ctx, c.a, chat, from, asked)
	if err != nil {
		return ChatView{}, err
	}
	return chatView(chat, ms), nil
}

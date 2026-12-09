package engine

import (
	"time"

	"github.com/i-Naji/gramux/internal/format"
)

// Account scopes every call. Nothing returned for one account is valid for another.
type Account struct{ Tenant, User string }

func (a Account) String() string { return a.Tenant + "/" + a.User }

// Login states.
const (
	LoginNone     = "none"            // no authorization and no login in progress
	LoginScan     = "waiting_scan"    // show URL as a QR code to the owner's Telegram app
	LoginPassword = "password_needed" // the account has two-step verification
	LoginDone     = "authorized"
	LoginFailed   = "failed"
)

// LoginState is where an account stands in connecting to Telegram.
type LoginState struct {
	State string `json:"state"`
	// URL is the login link to show as a QR code. It is a credential until
	// it expires: it goes to the owner's own screen and nowhere else.
	URL string `json:"url,omitempty"`
	// Expires is when the login link stops working. It is set only while
	// there is one.
	Expires time.Time `json:"expires,omitzero"`
	Reason  string    `json:"reason,omitempty"`
}

// Button kinds. Only a callback button can be pressed through the engine;
// the others are reported so a caller can see them.
const (
	ButtonCallback = "callback"
	ButtonURL      = "url"   // opens a link; URL is set
	ButtonOther    = "other" // payment, web app, login, game, inline switch and the like
)

// Button is one button of an inline keyboard.
type Button struct {
	Text   string `json:"text"`
	Kind   string `json:"kind"`
	URL    string `json:"url,omitempty"`
	Row    int    `json:"row"`
	Column int    `json:"column"`
	// Pressable is true for a callback button. Links, payments, logins
	// and web apps are shown and cannot be activated from here.
	Pressable bool `json:"pressable"`
}

// Placed is rows of buttons with each one's row, column and whether it can
// be pressed filled in.
func Placed(rows [][]Button) [][]Button {
	for r := range rows {
		for c := range rows[r] {
			b := &rows[r][c]
			b.Row, b.Column, b.Pressable = r, c, b.Kind == ButtonCallback
		}
	}
	return rows
}

// ChatMessage is one message of the chat between an account and a bot.
type ChatMessage struct {
	ID     int       `json:"id"`
	Date   time.Time `json:"date"`
	Edited time.Time `json:"edited,omitzero"`
	// Out is true for a message the account sent.
	Out  bool   `json:"out"`
	Text string `json:"text"`
	// From names the sender of a message the account received; FromID and
	// FromUsername identify them, since names repeat and change.
	From         string `json:"from,omitempty"`
	FromID       string `json:"from_id,omitempty"`
	FromUsername string `json:"from_username,omitempty"`
	// MentionsMe is true for a message that mentions the account or
	// replies to one of its messages.
	MentionsMe bool `json:"mentions_me,omitempty"`
	// Media names what the message carries besides text: photo, video,
	// voice, audio, video_note, sticker, gif, file, poll, location,
	// contact, service or other.
	Media string `json:"media,omitempty"`
	// Buttons is the inline keyboard under the message, by row.
	Buttons [][]Button `json:"buttons,omitempty"`
	// Keyboard is the reply keyboard the bot offered: texts to send.
	Keyboard [][]string `json:"keyboard,omitempty"`
	// ReplyTo is the message this one answers. ReplyPreview begins it, when
	// it is not on the same page.
	ReplyTo      int    `json:"reply_to,omitempty"`
	ReplyPreview string `json:"reply_preview,omitempty"`
	// Poll is the poll a message carries, with its results so far.
	Poll *Poll `json:"poll,omitempty"`
}

// Poll is a poll and how it stands.
type Poll struct {
	Question string       `json:"question"`
	Options  []PollOption `json:"options"`
	Multiple bool         `json:"multiple,omitempty"`
	Quiz     bool         `json:"quiz,omitempty"`
	Public   bool         `json:"public,omitempty"` // voters are shown
	Closed   bool         `json:"closed,omitempty"`
	Voters   int          `json:"voters"`
}

// PollOption is one answer of a poll. Chosen marks the account's vote.
type PollOption struct {
	Text    string `json:"text"`
	Voters  int    `json:"voters"`
	Chosen  bool   `json:"chosen,omitempty"`
	Correct bool   `json:"correct,omitempty"`
}

// Chat is one entry of the account's chat list.
type Chat struct {
	// ID names the chat for this account: "user:N", "chat:N" or
	// "channel:N", by Telegram's ID space.
	ID       string `json:"id"`
	Kind     string `json:"kind"` // user, bot, group, supergroup or channel
	Title    string `json:"title"`
	Username string `json:"username,omitempty"`
	Unread   int    `json:"unread"`
	// Mentions are unread messages that mention the account.
	Mentions      int       `json:"mentions,omitempty"`
	LastMessageID int       `json:"last_message_id,omitempty"`
	LastDate      time.Time `json:"last_date,omitzero"`
	// LastReadID is the newest message the account has read; the unread
	// messages are the ones after it.
	LastReadID int  `json:"last_read_id,omitempty"`
	Pinned     bool `json:"pinned,omitempty"`
	Archived   bool `json:"archived,omitempty"`
	// MarkedUnread is the owner's "mark as unread".
	MarkedUnread bool      `json:"marked_unread,omitempty"`
	MutedUntil   time.Time `json:"muted_until,omitzero"`
	// Access is what the caller may do in the chat; nil is nothing.
	Access *ChatAccess `json:"access,omitempty"`
}

// ChatQuery selects chats from the list.
type ChatQuery struct {
	Kind     string
	Unread   bool // only chats with unread messages
	Archived bool // include the archive
	// NotMutedAt leaves out the chats that are muted at that time.
	NotMutedAt time.Time
	Limit      int
	// Refresh loads the list from Telegram again first.
	Refresh bool
}

// ChatPage is a selection from the chat list with the counts of the whole
// list: per kind, "unread", "archived" and "all".
type ChatPage struct {
	Chats  []Chat         `json:"chats"`
	Counts map[string]int `json:"counts"`
	// Updated is when the list was last loaded whole from Telegram. Since
	// then it follows the account's updates.
	Updated time.Time `json:"updated"`
	// Partial is true when only the newest chats were read; the counts are
	// then of these.
	Partial bool `json:"partial,omitempty"`
}

// HistoryQuery selects messages of a chat: at most Limit, older than
// BeforeID and newer than AfterID when they are set.
type HistoryQuery struct {
	BeforeID, AfterID, Limit int
	// BeforeDate, when set and there is no id, starts the page just before
	// that time.
	BeforeDate time.Time
}

// SearchQuery selects the messages of one chat that contain Text: at most
// Limit, older than BeforeID when it is set.
type SearchQuery struct {
	Text     string
	BeforeID int
	Limit    int
	// From keeps to messages from one person, "user:N".
	From string
	// Filter keeps to one kind: a SearchFilters key.
	Filter string
	// Since and Until, when set, keep to messages sent from Since and
	// before Until.
	Since, Until time.Time
}

// FoundMessage is a message found by a search across chats.
type FoundMessage struct {
	// Chat is the id of the chat the message is in, as in the chat list.
	Chat      string `json:"chat"`
	ChatTitle string `json:"chat_title,omitempty"`
	// Link is the message's address, when it is in a public channel.
	Link string `json:"link,omitempty"`
	ChatMessage
}

// GlobalQuery selects messages across all the account's chats that contain
// Text. Kind, when set, keeps to chats with people ("user"), groups
// ("group") or broadcast channels ("channel"). Cursor continues an earlier
// page.
type GlobalQuery struct {
	Text string
	Kind string
	// Filter keeps to one kind of media: a SearchFilters key that is not
	// mentions or pinned.
	Filter string
	Cursor string
	Limit  int
	// Since and Until, when set, keep to messages sent from Since and
	// before Until.
	Since, Until time.Time
}

// GlobalPage is one page of a search across chats, newest first. Next is
// empty when there is nothing more.
type GlobalPage struct {
	Messages []FoundMessage
	Next     string
}

// Found is a person, bot, group or channel found by name.
type Found struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"` // user, bot, group, supergroup or channel
	Title    string `json:"title"`
	Username string `json:"username,omitempty"`
	// Members is how many a group or channel has, when Telegram says.
	Members int `json:"members,omitempty"`
	// InList is true when the chat is in the account's chat list, where
	// the other chat tools can reach it.
	InList bool `json:"in_list"`
	// Access is what the caller may do in the chat; nil is nothing.
	Access *ChatAccess `json:"access,omitempty"`
}

// ChatAccess is what a caller may do in a chat beyond seeing it.
type ChatAccess struct {
	Read bool `json:"read,omitempty"`
	Send bool `json:"send,omitempty"`
}

// SendOptions go with any send to a chat.
type SendOptions struct {
	// ReplyTo is the message it answers, 0 for none.
	ReplyTo int
	// Entities format the text: bold, links, code and so on.
	Entities []format.Entity
}

// SearchFilters are the kinds a search can keep to, with what each keeps.
var SearchFilters = map[string]string{
	"photo": "photos", "video": "videos", "voice": "voice notes", "round": "video notes", "file": "files",
	"link": "messages with links", "music": "music", "gif": "GIFs",
	"mentions": "messages that mention the account", "pinned": "pinned messages",
}

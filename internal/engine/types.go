package engine

import (
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/i-Naji/gramux/internal/format"
)

// Account scopes every call. Nothing returned for one account is valid for another.
type Account struct{ Tenant, User string }

func (a Account) String() string { return a.Tenant + "/" + a.User }

// Membership is what the account currently is in a peer.
type Membership int

const (
	NotMember Membership = iota
	Member
	Pending // a join request is awaiting approval
	// JoinUnknown: a request to join had no answer. It may wait for an admin,
	// and Telegram does not say so.
	JoinUnknown
)

// JoinOutcome is the typed result of asking to join.
type JoinOutcome int

const (
	Joined JoinOutcome = iota
	AlreadyMember
	Requested // sent, approval pending
	// Unanswered: an earlier request had no answer, so none was sent now. See
	// Research.JoinAgain.
	Unanswered
)

// MsgRef identifies a message inside one account.
type MsgRef struct {
	Peer string
	ID   int
}

func (r MsgRef) String() string { return fmt.Sprintf("%s/%d", r.Peer, r.ID) }

// Message is the engine-neutral record the job layer turns into evidence.
type Message struct {
	Ref     MsgRef
	Date    time.Time
	Text    string
	Author  string
	Link    string // filled by Engine.Link only; never invented by the host
	Public  bool
	Forward *MsgRef   // original identity when the message is a forward
	Edited  time.Time // zero when never edited; orders competing versions
	ReplyTo int
}

// Cursor is opaque and scoped to the account and peer that produced it.
type Cursor string

// Page is one history read, newest first.
type Page struct {
	Messages []Message
	Next     Cursor
	End      bool // no further records exist
}

// Login states.
const (
	LoginNone     = "none"            // no authorization and no login in progress
	LoginScan     = "waiting_scan"    // show URL as a QR code to the owner's Telegram app
	LoginCode     = "code_needed"     // Telegram sent a code for the phone number
	LoginPassword = "password_needed" // the account has two-step verification
	LoginDone     = "authorized"
	LoginFailed   = "failed"
)

// How Telegram sent a login code.
const (
	SentToApp      = "app"      // a message in the owner's Telegram apps
	SentBySMS      = "sms"      // a text message
	SentByCall     = "call"     // a voice call that says it
	SentToFragment = "fragment" // fragment.com, for a number bought there
	SentAsWord     = "word"     // a text message with a word
	SentAsPhrase   = "phrase"   // a text message with a phrase
)

// LoginState is where an account stands in connecting to Telegram.
type LoginState struct {
	State string `json:"state"`
	// URL is the login link to show as a QR code. It is a credential until
	// it expires: it goes to the owner's own screen and nowhere else.
	URL string `json:"url,omitempty"`
	// Expires is when the login link stops working, or the code is no longer
	// waited for. It is set only while there is one.
	Expires time.Time `json:"expires,omitzero"`
	// Sent and Length say how the code of LoginCode came, and how many
	// characters it has if that is known. The code itself is never here.
	Sent   string `json:"sent,omitempty"`
	Length int    `json:"length,omitempty"`
	Reason string `json:"reason,omitempty"`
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
	// Digest tells what the button sends to the bot from anything else it
	// could send. What it sends is not shown.
	Digest string `json:"-"`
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
	// Links are where parts of the text lead that do not say so.
	Links []TextLink `json:"-"`
	// Digest, from MessagesByID, stands for all that a forward would carry.
	Digest string `json:"-"`
}

// TextLink is a part of a text that opens an address when it is touched. Text
// is empty for a preview that is shown under the message.
type TextLink struct {
	Text string
	URL  string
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

// OutPoll is a poll to send. Correct is the index of the right answer of
// a quiz.
type OutPoll struct {
	Question string
	Options  []string
	Multiple bool
	Quiz     bool
	Correct  int
	Public   bool
}

// Chat organisation, as the owner does it in their own app.
const (
	Archive   = "archive"
	Unarchive = "unarchive"
	Mute      = "mute"
	Unmute    = "unmute"
	PinChat   = "pin"
	UnpinChat = "unpin"
	Leave     = "leave"
)

// CallbackAnswer is what a bot answered to a pressed button.
type CallbackAnswer struct {
	Text  string `json:"text,omitempty"`
	Alert bool   `json:"alert,omitempty"` // shown as a dialog, not a toast
	URL   string `json:"url,omitempty"`   // a link the bot asks to open; it is not opened
	// NoAnswer is true when the press was delivered and the bot did not
	// answer in time. Its messages may still change.
	NoAnswer bool `json:"no_answer,omitempty"`
}

// ApprovalPrefix starts the data of the buttons of the service's own cards,
// with which the owner approves what agents ask for.
const ApprovalPrefix = "apv:"

// BotInfo names a bot.
type BotInfo struct {
	// ID is the account's chat with the bot, "user:N".
	ID       string `json:"id"`
	Username string `json:"username"` // "@name", lower case
	Title    string `json:"title,omitempty"`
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
// BeforeID and newer than AfterID when they are set. It gives the newest page
// of those, but with AfterID alone the oldest one after it. So a caller pages
// back with BeforeID, or on with AfterID alone, and passes the page's Next.
type HistoryQuery struct {
	BeforeID, AfterID, Limit int
	// BeforeDate, when set and there is no id, starts the page just before
	// that time.
	BeforeDate time.Time
}

// HistoryPage is a page of a chat, oldest first. A page can be short, or have
// no message at all, though more follow: what cannot be shown is left out. Only
// End says that there is nothing more in the direction of the query.
type HistoryPage struct {
	Messages []ChatMessage
	// Next is the BeforeID, or with AfterID alone the AfterID, of the next page.
	Next int
	End  bool
}

// ErrStalled is the error of a page that does not lead on.
var ErrStalled = fmt.Errorf("%w: a page of the chat did not lead on", ErrUnavailable)

// Turn fills in Next and End from the message numbers that a page had before any
// was left out. Without any it is the end.
func (p *HistoryPage) Turn(q HistoryQuery, ids []int) error {
	forward := q.AfterID > 0 && q.BeforeID == 0
	if len(ids) == 0 {
		p.End, p.Next = true, q.BeforeID
		if forward {
			p.Next = q.AfterID
		}
		return nil
	}
	if forward {
		if p.Next = slices.Max(ids); p.Next <= q.AfterID {
			return ErrStalled
		}
		return nil
	}
	if p.Next = slices.Min(ids); q.BeforeID > 0 && p.Next >= q.BeforeID {
		return ErrStalled
	}
	return nil
}

// FileInfo describes the file of a message.
type FileInfo struct {
	Name     string `json:"name"`
	MimeType string `json:"mime_type"`
	Size     int64  `json:"size"`
	Media    string `json:"media"` // as ChatMessage.Media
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

// Telegram's file sizes for a user account: uploads of 4000 parts of 512
// KiB, twice that with Premium; files themselves go up to the larger.
const (
	MaxUpload        = 4000 * 512 << 10
	MaxPremiumUpload = 8000 * 512 << 10
	MaxDownload      = MaxPremiumUpload
)

// FileLimits are the largest files the account may send and fetch.
type FileLimits struct {
	Upload   int64 `json:"upload"`
	Download int64 `json:"download"`
	Premium  bool  `json:"premium"`
}

// Contact is a person in the account's contacts. Phone numbers are not
// carried.
type Contact struct {
	ID       string `json:"id"` // "user:N"
	Name     string `json:"name"`
	Username string `json:"username,omitempty"`
	// Mutual is true when the person has the account in their contacts too.
	Mutual bool `json:"mutual,omitempty"`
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

// OutFile is a file to upload. Open returns its Size bytes, or an error
// when they are no longer what was described.
type OutFile struct {
	Name     string
	MimeType string
	Size     int64
	Open     func() (io.ReadCloser, error)
	// Kind says how Telegram shows it; "" is as a file.
	Kind string
	// Length is how long a voice or video note plays, Side how wide and
	// high a video note is.
	Length time.Duration
	Side   int
}

// Kinds of an OutFile.
const (
	AsPhoto     = "photo"      // an image, which Telegram compresses
	AsVoice     = "voice"      // a voice note
	AsVideoNote = "video_note" // a round video
)

// SendOptions go with any send to a chat.
type SendOptions struct {
	// ReplyTo is the message it answers, 0 for none.
	ReplyTo int
	// Buttons, for a bot account, is an inline keyboard under the message.
	Buttons [][]OutButton
	// Entities format the text: bold, links, code and so on.
	Entities []format.Entity
	// At is when Telegram sends it; zero is now. Until then it is one of
	// the chat's scheduled messages, with an identifier among those.
	At time.Time
	// SendAs, when set, is a channel the account sends as instead of
	// itself, where the chat allows it.
	SendAs string
}

// Upload is a file Telegram keeps, ready to be sent to the chat it was
// uploaded for, any number of times. Handle is the engine's own.
type Upload struct{ Handle any }

// Thread is the answers to one message: the comments under a channel's
// post, or the messages of a forum topic, oldest first.
type Thread struct {
	// Chat is the chat the answers are in: for comments, the channel's
	// discussion group.
	Chat     string        `json:"chat"`
	Messages []ChatMessage `json:"messages"`
	Count    int           `json:"count"` // of the whole thread
}

// Topic is one topic of a forum. Its messages are the thread of its ID.
type Topic struct {
	ID            int       `json:"id"`
	Title         string    `json:"title"`
	Unread        int       `json:"unread"`
	Mentions      int       `json:"mentions,omitempty"`
	LastMessageID int       `json:"last_message_id,omitempty"`
	LastDate      time.Time `json:"last_date,omitzero"`
	LastReadID    int       `json:"last_read_id,omitempty"`
	Pinned        bool      `json:"pinned,omitempty"`
	Closed        bool      `json:"closed,omitempty"`
}

// TopicPage is one page of a forum's topics. Next is empty when there is
// nothing more.
type TopicPage struct {
	Topics []Topic `json:"topics"`
	Count  int     `json:"count"`
	Next   string  `json:"next,omitempty"`
}

// When a person was last seen, as far as they let others know.
const (
	SeenOnline  = "online"
	SeenAt      = "at" // LastSeenAt says when
	SeenRecent  = "recently"
	SeenInWeek  = "within_a_week"
	SeenInMonth = "within_a_month"
	SeenLongAgo = "long_ago"
)

// ChatInfo is what a person or chat says about itself.
type ChatInfo struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Username string `json:"username,omitempty"`
	About    string `json:"about,omitempty"`
	Verified bool   `json:"verified,omitempty"`
	// Warning is "scam" or "fake" when Telegram marked the chat as such.
	Warning  string `json:"warning,omitempty"`
	PinnedID int    `json:"pinned_id,omitempty"`

	// For a group or channel.
	Members int `json:"members,omitempty"`
	Online  int `json:"online,omitempty"`
	// LinkedChat is a channel's discussion group, or a group's channel.
	LinkedChat string `json:"linked_chat,omitempty"`
	Forum      bool   `json:"forum,omitempty"`     // it has topics
	SlowMode   int    `json:"slow_mode,omitempty"` // seconds between messages

	// For a person.
	LastSeen    string    `json:"last_seen,omitempty"`
	LastSeenAt  time.Time `json:"last_seen_at,omitzero"`
	CommonChats int       `json:"common_chats,omitempty"`
	Contact     bool      `json:"contact,omitempty"`
	Blocked     bool      `json:"blocked,omitempty"` // by the account
}

// ProfilePhoto is one of a person's profile photos.
type ProfilePhoto struct {
	ID   string    `json:"id"`
	Date time.Time `json:"date"`
}

// Person is who did something to a message, and when.
type Person struct {
	ID       string    `json:"id"`
	Name     string    `json:"name,omitempty"`
	Date     time.Time `json:"date,omitzero"`
	Reaction string    `json:"reaction,omitempty"`
}

// What is known of who read a message.
const (
	ReadByOther  = "read"
	NotReadYet   = "unread"
	ReadHidden   = "hidden"    // privacy settings keep it
	ReadTooOld   = "too_old"   // Telegram keeps it for days only
	ReadTooMany  = "too_many"  // the group is too large for it
	ReadNotShown = "not_shown" // not a message this is told of
)

// Readers says whether a message the account sent was read. In a private
// chat ReadAt says when; in a small group People says by whom.
type Readers struct {
	State  string    `json:"state"`
	ReadAt time.Time `json:"read_at,omitzero"`
	People []Person  `json:"people,omitempty"`
}

// ReactionPage is who reacted to a message. Next is empty when there is
// nothing more.
type ReactionPage struct {
	Count  int      `json:"count"`
	People []Person `json:"people"`
	Next   string   `json:"next,omitempty"`
}

// What Unseen lists and ClearUnseen clears.
const (
	UnseenMentions  = "mentions"
	UnseenReactions = "reactions"
)

// SavedChat is one part of Saved Messages: what was saved from one chat.
type SavedChat struct {
	ID            string    `json:"id"`
	Title         string    `json:"title,omitempty"`
	LastMessageID int       `json:"last_message_id,omitempty"`
	LastDate      time.Time `json:"last_date,omitzero"`
	Pinned        bool      `json:"pinned,omitempty"`
}

// SavedPage is one page of them. Next is empty when there is nothing more.
type SavedPage struct {
	Chats []SavedChat `json:"chats"`
	Next  string      `json:"next,omitempty"`
}

// Card is what a message can carry that is neither text nor a file: a
// place, a person's number, or a throw of dice. One of them is set.
type Card struct {
	Place   *Place  `json:"place,omitempty"`
	Contact *Number `json:"contact,omitempty"`
	Dice    string  `json:"dice,omitempty"` // the emoji thrown
}

// Table is a table in a message. Every row has one cell for each column. A
// cell that is a web address is a link; a column of numbers keeps to the
// right.
type Table struct {
	Title   string     `json:"title,omitempty"`
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
}

// Place is a point on the map; with a Title it is a venue.
type Place struct {
	Lat     float64 `json:"lat"`
	Long    float64 `json:"long"`
	Title   string  `json:"title,omitempty"`
	Address string  `json:"address,omitempty"`
}

// Number is a person's phone number, as one shares a contact.
type Number struct {
	Phone     string `json:"phone"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name,omitempty"`
}

// Draft is text the account began to write in a chat and has not sent.
type Draft struct {
	Chat    string    `json:"chat"`
	Title   string    `json:"title,omitempty"`
	Text    string    `json:"text"`
	ReplyTo int       `json:"reply_to,omitempty"`
	Date    time.Time `json:"date,omitzero"`
}

// What the other side can be shown the account is doing.
const (
	Typing         = "typing"
	RecordingVoice = "recording_voice"
	SendingFile    = "sending_file"
	DoingNothing   = "nothing" // takes it away
)

// Ballot is how one person voted: the answers they chose, by index.
type Ballot struct {
	ID      string    `json:"id"`
	Name    string    `json:"name,omitempty"`
	Date    time.Time `json:"date,omitzero"`
	Options []int     `json:"options"`
}

// BallotPage is who voted in a poll. Next is empty when there is nothing
// more.
type BallotPage struct {
	Count   int      `json:"count"`
	Ballots []Ballot `json:"ballots"`
	Next    string   `json:"next,omitempty"`
}

// InlineResult is one thing a bot offers for a query typed after its name.
type InlineResult struct {
	ID          string `json:"id"`
	Type        string `json:"type"` // article, photo, gif, voice...
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url,omitempty"`
	Text        string `json:"text,omitempty"` // of the message it would send
	// Links and Buttons are those of that message.
	Links   []TextLink `json:"-"`
	Buttons [][]Button `json:"-"`
	// Digest stands for all that it would send.
	Digest string `json:"-"`
}

// InlinePage is one page of them. Next is empty when there is nothing more.
type InlinePage struct {
	Results []InlineResult `json:"results"`
	Next    string         `json:"next,omitempty"`
}

// LinkPreview is what Telegram shows under a link.
type LinkPreview struct {
	URL         string `json:"url"`
	Site        string `json:"site,omitempty"`
	Type        string `json:"type,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Author      string `json:"author,omitempty"`
	// Pending means Telegram is still fetching it: ask again.
	Pending bool `json:"pending,omitempty"`
	// None means the link has no preview.
	None bool `json:"none,omitempty"`
}

// OutButton is an inline button a bot puts under its message: it either
// sends Data back to the bot when pressed, or opens URL.
type OutButton struct {
	Text string `json:"text"`
	Data string `json:"data,omitempty"`
	URL  string `json:"url,omitempty"`
}

// BotCommand is an entry of a bot's command menu.
type BotCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

// Folder is one of the account's chat folders. Include holds its pinned and
// always included chats; the flags take in every chat of a kind, less the
// excluded ones.
type Folder struct {
	ID      int      `json:"id"`
	Title   string   `json:"title"`
	Include []string `json:"include,omitempty"`
	Exclude []string `json:"exclude,omitempty"`

	Contacts, NonContacts, Groups, Channels, Bots bool

	ExcludeMuted, ExcludeRead, ExcludeArchived bool
}

// ByKind reports whether the folder takes in chats by kind, beyond those it
// names.
func (f Folder) ByKind() bool {
	return f.Contacts || f.NonContacts || f.Groups || f.Channels || f.Bots
}

// SearchFilters are the kinds a search can keep to, with what each keeps.
var SearchFilters = map[string]string{
	"photo": "photos", "video": "videos", "voice": "voice notes", "round": "video notes", "file": "files",
	"link": "messages with links", "music": "music", "gif": "GIFs",
	"mentions": "messages that mention the account", "pinned": "pinned messages",
}

// BotHealth is how a bot account's connection is doing.
type BotHealth struct {
	Connected  bool      `json:"connected"`
	Username   string    `json:"username,omitempty"`
	Since      time.Time `json:"connected_since,omitzero"`
	LastUpdate time.Time `json:"last_update,omitzero"`
}

// AdminOp is one management operation of the admin profile.
type AdminOp struct {
	Op        string    `json:"op"`
	Chat      string    `json:"chat,omitempty"`
	User      string    `json:"user,omitempty"` // a person, "user:N"
	Users     []string  `json:"users,omitempty"`
	Phone     string    `json:"phone,omitempty"`
	FirstName string    `json:"first_name,omitempty"`
	LastName  string    `json:"last_name,omitempty"`
	Title     string    `json:"title,omitempty"`
	About     string    `json:"about,omitempty"`
	Kind      string    `json:"kind,omitempty"` // group, supergroup, channel, forum
	FolderID  int       `json:"folder_id,omitempty"`
	Chats     []string  `json:"chats,omitempty"`
	TopicID   int       `json:"topic_id,omitempty"`
	Seconds   int       `json:"seconds,omitempty"`
	Until     time.Time `json:"until,omitzero"`
	Link      string    `json:"link,omitempty"`
	Limit     int       `json:"limit,omitempty"`
	Request   bool      `json:"request,omitempty"` // an invite link that needs approval to join
	Rank      string    `json:"rank,omitempty"`
	// Privacy: Key names the setting, Value its base (everybody, contacts,
	// nobody); Allow, Disallow and Clear change exceptions, people or
	// groups, leaving the rest as it is.
	Key      string   `json:"key,omitempty"`
	Value    string   `json:"value,omitempty"`
	Allow    []string `json:"allow,omitempty"`
	Disallow []string `json:"disallow,omitempty"`
	Clear    []string `json:"clear,omitempty"`
	// Session names a session from sessions, to end it.
	Session string `json:"session,omitempty"`
	// Stickers: Set is a sticker set's short name, Index the sticker in it
	// or Emoji the one for that emoji.
	Set   string `json:"set,omitempty"`
	Index int    `json:"index,omitempty"`
	Emoji string `json:"emoji,omitempty"`
	// A story's file: Path in the files folder, or Data with Name. File is
	// what they name, found by the service.
	Path string   `json:"path,omitempty"`
	Data string   `json:"data,omitempty"`
	Name string   `json:"name,omitempty"`
	File *OutFile `json:"-"`
	// OwnBan makes unban end only a ban by the account itself, and look first.
	// It is for the end of a kick, and not for a caller to say.
	OwnBan bool `json:"-"`
}

// AdminItem is one entry of what an admin operation lists.
type AdminItem struct {
	ID       string    `json:"id,omitempty"`
	Name     string    `json:"name,omitempty"`
	Username string    `json:"username,omitempty"`
	Role     string    `json:"role,omitempty"`
	Date     time.Time `json:"date,omitzero"`
	Detail   string    `json:"detail,omitempty"`
}

// StillMember is what an unban with OwnBan answers when there is no ban, and the
// person is in the chat.
const StillMember = "still a member"

// NoBans is what it answers in a basic group, which has none: whether the
// person was removed is not known by it.
const NoBans = "no bans here"

// AdminResult is what an admin operation did or found.
type AdminResult struct {
	Done  string      `json:"done,omitempty"`
	Chat  string      `json:"chat,omitempty"`
	Link  string      `json:"link,omitempty"`
	ID    int         `json:"id,omitempty"`
	Items []AdminItem `json:"items,omitempty"`
	// Steps are those that were made of an operation that stopped before its
	// end, and Note what that means and what to do.
	Steps []string `json:"steps_done,omitempty"`
	Note  string   `json:"note,omitempty"`
}

// InlineArticle is one answer to an inline query: a title and description
// shown in the list, and the text it sends when chosen.
type InlineArticle struct {
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Text        string `json:"text"`
}

// Package engine is the service-facing contract every Telegram adapter
// implements. It carries no engine types: peers and messages are identified
// by the caller's account plus stable string and integer IDs.
package engine

import (
	"context"
	"io"
	"time"
)

// Research is the read and membership surface used by a research job.
// Resolve, Membership, Search, History, Link and Fetch are reads. Join and
// Send mutate Telegram.
type Research interface {
	// Resolve takes the owner's reference, "@handle" or "+invitehash", and
	// returns the name every other call uses for the peer. It is the one that
	// was asked for, also when the channel is known by another. Which
	// references an owner may name is decided above the engine.
	Resolve(ctx context.Context, a Account, ref string) (peer string, err error)
	Membership(ctx context.Context, a Account, peer string) (Membership, error)
	// Join asks once. An error that is no refusal means that nobody knows what
	// came of it; then, and while a request waits, it asks no second time.
	Join(ctx context.Context, a Account, peer string) (JoinOutcome, error)
	// JoinAgain asks once more although a request waits or had no answer, if
	// that still is what Membership said. If not, it is as Join.
	JoinAgain(ctx context.Context, a Account, peer string, was Membership) (JoinOutcome, error)
	// Record is the one name that all names of a channel have in common. It is
	// for comparing, and can be a private link that the caller never named.
	Record(ctx context.Context, a Account, peer string) (string, error)
	Search(ctx context.Context, a Account, peer, term string) ([]Message, error)
	History(ctx context.Context, a Account, peer string, c Cursor) (Page, error)
	// Link asks the engine for the message's link. It is a separate call
	// because both real engines need a request per message for it, so the
	// job asks only for messages it will cite.
	Link(ctx context.Context, a Account, ref MsgRef) (string, error)
	// Fetch re-reads messages by ID. gone lists the ones Telegram no longer
	// has, which is how a retained copy learns of a deletion it missed.
	Fetch(ctx context.Context, a Account, refs []MsgRef) (found []Message, gone []MsgRef, err error)
	// Send posts text to the account's own Saved Messages under an
	// identifier the caller stored beforehand, and returns the message ID.
	// FloodWait, ErrDenied and ErrRejected mean it was not applied. Any
	// other error leaves the outcome unknown.
	Send(ctx context.Context, a Account, id int64, text string) (msgID int, err error)
}

// Login connects an account to Telegram by QR code. The owner scans the
// code with a Telegram app that is already signed in; no phone number or
// login code passes through the service.
type Login interface {
	// StartLogin begins a login, or returns the one in progress with a
	// fresh code if the last one expired.
	StartLogin(ctx context.Context, a Account) (LoginState, error)
	LoginStatus(ctx context.Context, a Account) (LoginState, error)
	// SubmitPassword answers LoginPassword. The password is used for the
	// one check and not kept.
	SubmitPassword(ctx context.Context, a Account, password string) (LoginState, error)
}

// BotChat lets an account talk to a bot. Every method names the bot by the
// username ResolveBot returned. SendToBot, StartBot and PressButton change
// things outside the service: each is one explicit call, and nothing a bot
// writes is ever acted on by the engine.
type BotChat interface {
	// ResolveBot answers ErrNotFound for a name that is not a bot.
	ResolveBot(ctx context.Context, a Account, username string) (BotInfo, error)
	// BotMessages returns the newest limit messages with an ID above
	// afterID, oldest first.
	BotMessages(ctx context.Context, a Account, bot string, afterID, limit int) ([]ChatMessage, error)
	// WatchBot says when something changes in the chat with a bot: the
	// channel receives after a new message, an edit or a deletion the
	// account's updates bring. One receive can stand for several changes,
	// and for a deletion in another chat. stop ends the watch.
	WatchBot(ctx context.Context, a Account, bot string) (changes <-chan struct{}, stop func(), err error)
	// SendToBot sends text under an identifier the caller stored first.
	// ErrDuplicateSend means that identifier was already used.
	SendToBot(ctx context.Context, a Account, bot string, id int64, text string) (msgID int, err error)
	// StartBot sends /start, with a start parameter when param is set.
	StartBot(ctx context.Context, a Account, bot string, id int64, param string) (msgID int, err error)
	// FindButton looks at the button that PressButton would press, without
	// pressing it. Its errors are those of PressButton.
	FindButton(ctx context.Context, a Account, bot string, msgID, row, col int, expect string) (Button, error)
	// PressButton presses the callback button at row and col of a message,
	// if its text is still expect and, when digest is set, if it still has
	// the digest that FindButton gave. ErrNotFound: no such message or button.
	// ErrRejected: the button changed, or it is not a callback button.
	// ErrReserved: it is a button of one of the service's approval cards,
	// whichever bot shows it.
	PressButton(ctx context.Context, a Account, bot string, msgID, row, col int, expect, digest string) (CallbackAnswer, error)
}

// ChatList is the account's list of chats, kept locally as TDLib keeps it.
type ChatList interface {
	Chats(ctx context.Context, a Account, q ChatQuery) (ChatPage, error)
}

// ChatReader reads a chat of the account's list from Telegram when asked.
// Nothing read is kept, and nothing is marked as read.
type ChatReader interface {
	// ChatHistory returns messages oldest first. A chat that is not in the
	// list answers ErrNotFound.
	ChatHistory(ctx context.Context, a Account, chatID string, q HistoryQuery) (HistoryPage, error)
}

// FileFetcher downloads the file a message carries.
type FileFetcher interface {
	// DownloadFile writes the file of message msgID of a chat of the
	// account's list to w. A file over max bytes answers ErrTooLarge before
	// anything is fetched; a message that is not in the chat, or carries no
	// file, answers ErrNotFound.
	DownloadFile(ctx context.Context, a Account, chatID string, msgID int, max int64, w io.Writer) (FileInfo, error)
}

// ChatSearcher searches messages on Telegram's servers. Nothing found is
// kept, and nothing is marked as read.
type ChatSearcher interface {
	// SearchChat returns messages of a chat of the list, newest first. A
	// chat that is not in the list answers ErrNotFound.
	SearchChat(ctx context.Context, a Account, chatID string, q SearchQuery) ([]ChatMessage, error)
	// SearchAll searches every chat the account is in. A cursor that was
	// not issued by SearchAll answers ErrUnknownCursor.
	SearchAll(ctx context.Context, a Account, q GlobalQuery) (GlobalPage, error)
}

// ChatWaiter waits for new messages in a chat of the list.
type ChatWaiter interface {
	// WaitMessages returns the messages of a chat newer than afterID,
	// oldest first, as soon as there are any, or none when wait has passed.
	// With afterID 0 it waits for a message newer than the chat's newest.
	// newest is the newest message ID seen, to wait on from.
	WaitMessages(ctx context.Context, a Account, chatID string, afterID int, wait time.Duration) (msgs []ChatMessage, newest int, err error)
}

// ChatMarker marks chats of the list as read or unread, as the owner does
// in their own app. Marking as read sends read receipts: the other side
// sees its messages read.
type ChatMarker interface {
	// MarkRead marks the messages up to upToID as read; 0 marks them all.
	MarkRead(ctx context.Context, a Account, chatID string, upToID int) error
	// MarkUnread sets the chat's "mark as unread".
	MarkUnread(ctx context.Context, a Account, chatID string) error
}

// ChatSender sends text to a chat of the account's list, as a reply to
// message it answers when one is set. A send goes out under an identifier the
// caller stored first; ErrDuplicateSend means that identifier was already
// used, so the earlier send arrived.
type ChatSender interface {
	SendTo(ctx context.Context, a Account, chatID string, id int64, text string, o SendOptions) (msgID int, err error)
}

// ChatExtras is the rest of what the service does in the account's chats.
type ChatExtras interface {
	// FileLimits asks Telegram what the account is: Premium raises its
	// upload limit.
	FileLimits(ctx context.Context, a Account) (FileLimits, error)
	// Pin pins a message for everyone in the chat, or unpins it.
	Pin(ctx context.Context, a Account, chatID string, msgID int, unpin bool) error
	// Pinned returns the chat's pinned messages, newest first.
	Pinned(ctx context.Context, a Account, chatID string) ([]ChatMessage, error)
	// Around returns a message with up to n messages before and after it,
	// oldest first, and its public link when it has one.
	Around(ctx context.Context, a Account, chatID string, msgID, n int) (msgs []ChatMessage, link string, err error)
	// WaitAny returns the new messages the account's updates bring to the
	// chats keep accepts, as soon as there are any, or none when wait has
	// passed.
	WaitAny(ctx context.Context, a Account, keep func(chatID string) bool, wait time.Duration) ([]FoundMessage, error)
	// SendPoll sends a poll under an identifier the caller stored first.
	SendPoll(ctx context.Context, a Account, chatID string, id int64, p OutPoll, o SendOptions) (msgID int, err error)
	// Vote chooses answers of a poll, by index; none takes the vote back.
	Vote(ctx context.Context, a Account, chatID string, msgID int, options []int) error
	// Organize archives, mutes (until a time; zero is for ever), pins in
	// the list or leaves a chat, or undoes it.
	Organize(ctx context.Context, a Account, chatID, op string, until time.Time) error
	// Transcribe asks Telegram for the words of a voice or video note.
	// pending means Telegram is still at it: ask again.
	Transcribe(ctx context.Context, a Account, chatID string, msgID int) (text string, pending bool, err error)
	// SendAlbum sends 2 to 10 uploaded photos or files as one album with
	// one caption, under the identifiers firstID, firstID+1, ..., one per
	// file.
	SendAlbum(ctx context.Context, a Account, chatID string, firstID int64, files []Upload, caption string, o SendOptions) (msgIDs []int, err error)
}

// Directory finds people and chats by name. It reads only.
type Directory interface {
	Contacts(ctx context.Context, a Account) ([]Contact, error)
	// FindChats returns the account's own chats and contacts whose name
	// matches, then public ones.
	FindChats(ctx context.Context, a Account, query string, limit int) ([]Found, error)
	// ResolveName looks up a public username, with or without "@".
	// ErrNotFound means no one has it.
	ResolveName(ctx context.Context, a Account, username string) (Found, error)
}

// FileSender sends files to chats of the list. Uploading and sending are
// two calls, so a send asked again after a lost answer needs no second
// upload.
type FileSender interface {
	// Upload puts a file on Telegram for a chat. Nothing is sent by it: a
	// failure is ErrNotSent, a chat off the list ErrNotFound.
	Upload(ctx context.Context, a Account, chatID string, f OutFile) (Upload, error)
	// SendFile sends an uploaded file under an identifier the caller
	// stored; ErrDuplicateSend means that identifier was already used, so
	// the earlier send arrived.
	SendFile(ctx context.Context, a Account, chatID string, id int64, up Upload, caption string, o SendOptions) (msgID int, err error)
}

// MessageEditor changes messages in chats of the list. ErrRejected means
// Telegram, or the engine, refused: the message is not the account's to
// change, or the change is not allowed.
type MessageEditor interface {
	// EditMessage replaces the text of one of the account's own messages.
	// Text that is already the message's changes nothing and is no error.
	EditMessage(ctx context.Context, a Account, chatID string, msgID int, text string) error
	// DeleteMessages deletes the account's own messages for everyone. If
	// any of them is not the account's, or not in the chat, nothing is
	// deleted.
	DeleteMessages(ctx context.Context, a Account, chatID string, ids []int) error
	// MessagesByID returns messages of a chat in the order asked, with their
	// Links and Digest. ErrNotFound means that one of them is not in the chat,
	// whichever other chat of the account has that number.
	MessagesByID(ctx context.Context, a Account, chatID string, ids []int) ([]ChatMessage, error)
	// Forward forwards messages of one chat to another under the
	// identifiers firstID, firstID+1, ..., one per message, which the
	// caller stored first, and returns the new messages' IDs.
	// ErrDuplicateSend means the identifiers were used before, and ErrNotFound
	// that one of the messages is not in fromChat.
	Forward(ctx context.Context, a Account, fromChat string, ids []int, toChat string, firstID int64) (msgIDs []int, err error)
	// React sets the account's reaction to a message; "" takes it away.
	React(ctx context.Context, a Account, chatID string, msgID int, emoji string) error
}

// Threads reads comments and forum topics in chats of the list.
type Threads interface {
	// Thread returns the answers to a message, of the channel post rootID
	// or in the topic rootID.
	Thread(ctx context.Context, a Account, chatID string, rootID int, q HistoryQuery) (Thread, error)
	// Topics lists a forum's topics, those whose title holds text when it
	// is set. A cursor it did not give is ErrUnknownCursor.
	Topics(ctx context.Context, a Account, chatID, text, cursor string, limit int) (TopicPage, error)
	// MarkTopicRead marks a topic read up to a message.
	MarkTopicRead(ctx context.Context, a Account, chatID string, topicID, upToID int) error
}

// Details says more about chats of the list, the people in them and what
// became of messages.
type Details interface {
	ChatInfo(ctx context.Context, a Account, chatID string) (ChatInfo, error)
	// ProfilePhotos returns a person's newest profile photos and how many
	// there are.
	ProfilePhotos(ctx context.Context, a Account, chatID string, limit int) (photos []ProfilePhoto, total int, err error)
	// DownloadProfilePhoto writes one of them, at most max bytes, to w.
	DownloadProfilePhoto(ctx context.Context, a Account, chatID, photoID string, max int64, w io.Writer) (FileInfo, error)
	// CommonChats returns the groups a person and the account are both in,
	// after the one named by afterID when it is set.
	CommonChats(ctx context.Context, a Account, chatID, afterID string, limit int) ([]Found, error)
	Readers(ctx context.Context, a Account, chatID string, msgID int) (Readers, error)
	Reactions(ctx context.Context, a Account, chatID string, msgID int, cursor string, limit int) (ReactionPage, error)
	// Unseen returns the messages with mentions of the account, or with
	// reactions to its messages, that it has not seen, newest first.
	Unseen(ctx context.Context, a Account, chatID, what string, limit int) ([]ChatMessage, error)
	// ClearUnseen marks all of them seen.
	ClearUnseen(ctx context.Context, a Account, chatID, what string) error
}

// Library reads what is neither a chat of the list nor a search in one:
// posts of public channels by hashtag, and the parts of Saved Messages.
type Library interface {
	// SearchPosts finds posts of public channels that carry a hashtag. It
	// never pays for a search.
	SearchPosts(ctx context.Context, a Account, hashtag, cursor string, limit int) (GlobalPage, error)
	// SavedChats lists the parts of Saved Messages, chatID being the
	// account's chat with itself; any other chat is ErrRejected.
	SavedChats(ctx context.Context, a Account, chatID, cursor string, limit int) (SavedPage, error)
	// SavedHistory returns what was saved from one chat, oldest first.
	SavedHistory(ctx context.Context, a Account, chatID, from string, q HistoryQuery) ([]ChatMessage, error)
}

// Composer sends what is neither text, file nor poll, and prepares what is
// sent later. Failures are as for ChatSender.
type Composer interface {
	// SendCard sends a place, a contact or a throw of dice, whose value it
	// returns.
	SendCard(ctx context.Context, a Account, chatID string, id int64, card Card, o SendOptions) (msgID, value int, err error)
	// SendTables sends one message made of tables.
	SendTables(ctx context.Context, a Account, chatID string, id int64, tables []Table, o SendOptions) (msgID int, err error)
	// Scheduled returns the messages waiting to be sent to a chat; their
	// dates are when. SendScheduled sends some now and returns the numbers
	// they have as sent messages; DropScheduled never sends them.
	Scheduled(ctx context.Context, a Account, chatID string) ([]ChatMessage, error)
	SendScheduled(ctx context.Context, a Account, chatID string, ids []int) (sent []int, err error)
	DropScheduled(ctx context.Context, a Account, chatID string, ids []int) error
	// Drafts returns the drafts of every chat. SaveDraft replaces the one of
	// a chat; no text clears it.
	Drafts(ctx context.Context, a Account) ([]Draft, error)
	SaveDraft(ctx context.Context, a Account, chatID, text string, replyTo int) error
	// ShowDoing shows the other side what the account is doing, for a few
	// seconds.
	ShowDoing(ctx context.Context, a Account, chatID, what string) error
	// UnpinAll unpins every message of a chat.
	UnpinAll(ctx context.Context, a Account, chatID string) error
}

// Polls is what happens to a poll after it is sent.
type Polls interface {
	// ClosePoll ends a poll the account sent.
	ClosePoll(ctx context.Context, a Account, chatID string, msgID int) error
	// Ballots returns who voted in a public poll.
	Ballots(ctx context.Context, a Account, chatID string, msgID int, cursor string, limit int) (BallotPage, error)
}

// Inline talks to bots that answer a query typed after their name, in any
// chat.
type Inline interface {
	// InlineQuery asks a bot what it offers for a query in a chat.
	InlineQuery(ctx context.Context, a Account, chatID, bot, query, cursor string) (InlinePage, error)
	// SendInline asks again and sends the result with that ID and title, and
	// with that digest when one is given. When the bot no longer offers it,
	// it is ErrNotSent.
	SendInline(ctx context.Context, a Account, chatID string, id int64, bot, query, resultID, title, digest string, o SendOptions) (msgID int, err error)
}

// Language is what Telegram does with text.
type Language interface {
	// LinkPreview asks Telegram for the preview of a link. Telegram's own
	// servers fetch it.
	LinkPreview(ctx context.Context, a Account, url string) (LinkPreview, error)
	// Translate returns messages of a chat in another language, in order.
	Translate(ctx context.Context, a Account, chatID string, msgIDs []int, to string) ([]string, error)
}

// Unpairer is a login that can forget a bot account's paired owner, so
// that the next login pairs it again.
type Unpairer interface {
	Unpair(ctx context.Context, a Account) error
}

// PhoneLogin is a login that also takes a phone number and the code Telegram
// sends for it. Neither is kept once it was used.
type PhoneLogin interface {
	SubmitPhone(ctx context.Context, a Account, phone string) (LoginState, error)
	SubmitCode(ctx context.Context, a Account, code string) (LoginState, error)
	// ResendCode asks for the code again, in another way if there is one.
	ResendCode(ctx context.Context, a Account) (LoginState, error)
}

// SignOuter is a login that can end the authorization of an account at
// Telegram. It refuses one that other programs use as well.
type SignOuter interface {
	SignOut(ctx context.Context, a Account) error
}

// Self is an engine that knows an account's own user. Its chat, "user:N",
// is the account's Saved Messages.
type Self interface {
	SelfChat(ctx context.Context, a Account) (string, error)
}

// Chats is everything the service does in the account's own chats. Both
// engines implement all of it.
type Chats interface {
	ChatList
	ChatReader
	ChatSearcher
	ChatWaiter
	ChatMarker
	ChatSender
	MessageEditor
	FileSender
	FileFetcher
	Directory
	ChatExtras
	Threads
	Details
	Library
	Composer
	Polls
	Inline
	Language
	BotChat
}

// Folders lists an account's chat folders.
type Folders interface {
	Folders(ctx context.Context, a Account) ([]Folder, error)
}

// Admin carries out management operations: contacts, folders, groups and
// channels, topics, the profile and sessions.
type Admin interface {
	Admin(ctx context.Context, a Account, op AdminOp) (AdminResult, error)
}

// Copier forwards messages without their author, as new messages.
type Copier interface {
	Copy(ctx context.Context, a Account, fromChat string, ids []int, toChat string, firstID int64) ([]int, error)
}

// Package fake is the fixture-backed adapter. It behaves the way
// the scripted account says and knows nothing else.
package fake

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/botscript"
	"github.com/i-Naji/gramux/internal/fixture"
	"github.com/i-Naji/gramux/internal/format"
)

// Engine serves the fixture. Calls counts every operation by "op:peer".
type Engine struct {
	mu    sync.Mutex
	f     *fixture.Fixture
	Calls map[string]int
	// ChatMessages holds the messages of chats other than Alice's, oldest first.
	ChatMessages map[string][]engine.ChatMessage
	// LastAdmin is the last admin operation.
	LastAdmin engine.AdminOp
	// FolderList is what Folders returns.
	FolderList []engine.Folder
	// LastEntities is the formatting of the last formatted edit.
	LastEntities []format.Entity
	// LastChatQuery is the last query of the chat list.
	LastChatQuery engine.ChatQuery
	// LastHistory is the last query of a chat's messages.
	LastHistory engine.HistoryQuery
	// LastSearch and LastGlobal are the last searches of a chat and across
	// chats.
	LastSearch engine.SearchQuery
	LastGlobal engine.GlobalQuery
	// LastMark is the last chat marked, and how: "user:501 read:0".
	LastMark string
	// LastWait is how long the last wait for messages was asked to last.
	LastWait time.Duration
	// LastReply is the message the last send to a chat answered.
	LastReply int
	// LastReaction is the last reaction set: "user:502 20 👍".
	LastReaction string
	sent         map[int]sentMessage // messages sent to chats, by ID
	// LastFile is the last file sent to a chat.
	LastFile SentFile
	// LastFind is the limit of the last search for chats by name.
	LastFind int
	// Records of the last call of each kind, for tests.
	LastPin, LastVote, LastOrganize string
	LastAround                      int
	LastPoll                        engine.OutPoll
	LastAlbum                       []SentFile
	pins                            map[string][]int
	transcribing                    map[int]bool
	watches                         map[chan struct{}]bool
	// LastCard is the last card sent, Doings what the other side was shown,
	// and DraftIn the chat that has a draft.
	LastCard engine.Card
	// LastTables are the last tables sent.
	LastTables []engine.Table
	Doings     []string
	DraftIn    string
	// LastOptions went with the last send to a chat.
	LastOptions engine.SendOptions
	// LastAsk is what a call of details.go was asked last.
	LastAsk   string
	long      []engine.ChatMessage
	failRead  error
	readsLeft int
	// ExtraChats are added to the chat list. SlowHistory makes each read of
	// a chat take this long, and MaxReads is the most at once.
	ExtraChats        []engine.Chat
	SlowHistory       time.Duration
	MaxReads, reading int

	// SlowUpload makes each upload take this long, BeforeUpload runs in it
	// before the file is opened, and MaxUploads is the most at once.
	SlowUpload            time.Duration
	BeforeUpload          func()
	MaxUploads, uploading int
	// Slow makes each download take this long.
	Slow time.Duration
	// Limits are the account's file limits; a plain account's at first.
	Limits   engine.FileLimits
	chatSink map[int64]int
	fail     map[string]error
	loseSend int // answers of sends to lose, the next first

	offline map[engine.Account]bool
	flood   map[string]time.Duration
	login   map[engine.Account]engine.LoginState
	codes   int
	bots    map[engine.Account]*botscript.Chat
	// Passwords gives an account two-step verification.
	Passwords map[engine.Account]string
}

var _ engine.Login = (*Engine)(nil)

// StartLogin offers a code to an account that is not connected.
func (e *Engine) StartLogin(_ context.Context, a engine.Account) (engine.LoginState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.offline[a] {
		return engine.LoginState{State: engine.LoginDone}, nil
	}
	if e.login[a].State != engine.LoginPassword {
		e.codes++
		e.login[a] = engine.LoginState{
			State: engine.LoginScan, URL: fmt.Sprintf("tg://login?token=fixture-%d", e.codes),
			Expires: e.f.Now.Add(30 * time.Second),
		}
	}
	return e.login[a], nil
}

// LoginStatus reports where the account's login stands.
func (e *Engine) LoginStatus(_ context.Context, a engine.Account) (engine.LoginState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.offline[a] {
		return engine.LoginState{State: engine.LoginDone}, nil
	}
	if st, ok := e.login[a]; ok {
		return st, nil
	}
	return engine.LoginState{State: engine.LoginNone}, nil
}

// SubmitPassword answers two-step verification.
func (e *Engine) SubmitPassword(_ context.Context, a engine.Account, password string) (engine.LoginState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.login[a].State != engine.LoginPassword {
		return e.login[a], fmt.Errorf("%w: no password is expected for %s", engine.ErrRejected, a)
	}
	if password != e.Passwords[a] {
		st := engine.LoginState{State: engine.LoginPassword, Reason: "password_invalid"}
		e.login[a] = st
		return st, nil
	}
	delete(e.login, a)
	delete(e.offline, a)
	return engine.LoginState{State: engine.LoginDone}, nil
}

// Scan is the owner scanning the code with their Telegram app.
func (e *Engine) Scan(a engine.Account) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.login[a].State != engine.LoginScan {
		return
	}
	if e.Passwords[a] != "" {
		e.login[a] = engine.LoginState{State: engine.LoginPassword}
		return
	}
	delete(e.login, a)
	delete(e.offline, a)
}

// gate refuses a call of a disconnected account and applies an armed flood
// wait.
func (e *Engine) gate(a engine.Account, op string) error {
	if e.offline[a] {
		return engine.ErrNotAuthorized
	}
	if err, ok := e.fail[op]; ok {
		delete(e.fail, op)
		return err
	}
	if wait, ok := e.flood[op]; ok {
		delete(e.flood, op)
		return engine.FloodWait{Wait: wait}
	}
	return nil
}

// Disconnect makes the account behave as one with no Telegram authorization.
func (e *Engine) Disconnect(a engine.Account) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.offline[a] = true
}

// Connect undoes Disconnect.
func (e *Engine) Connect(a engine.Account) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.offline, a)
}

// Authorized reports whether the account is connected.
func (e *Engine) Authorized(a engine.Account) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return !e.offline[a]
}

// New builds the adapter in the fixture's initial membership state.
func New(f *fixture.Fixture) *Engine {
	e := &Engine{
		f:     f,
		Calls: map[string]int{},

		offline: map[engine.Account]bool{},
		flood:   map[string]time.Duration{},
		login:   map[engine.Account]engine.LoginState{},
		Limits:  engine.FileLimits{Upload: engine.MaxUpload, Download: engine.MaxDownload},
	}
	return e
}

var (
	_ engine.ChatList      = (*Engine)(nil)
	_ engine.ChatReader    = (*Engine)(nil)
	_ engine.ChatSearcher  = (*Engine)(nil)
	_ engine.ChatWaiter    = (*Engine)(nil)
	_ engine.ChatMarker    = (*Engine)(nil)
	_ engine.ChatSender    = (*Engine)(nil)
	_ engine.MessageEditor = (*Engine)(nil)
	_ engine.FileSender    = (*Engine)(nil)
	_ engine.FileFetcher   = (*Engine)(nil)
	_ engine.Directory     = (*Engine)(nil)
	_ engine.ChatExtras    = (*Engine)(nil)
)

package app

import (
	"errors"
	"time"

	"github.com/i-Naji/gramux/internal/caps"
)

// Scopes a grant can carry.
const (
	// ScopeResearch allows starting, inspecting and cancelling jobs and
	// reading their results.
	ScopeResearch = "research"
	// ScopeJoin allows a job to join or ask to join its sources.
	ScopeJoin = "join"
	// ScopeDeliver allows a job to send its result to the account's Saved
	// Messages.
	ScopeDeliver = "deliver"
	// ScopeEvidence allows reading the text of the posts in a result.
	// Without it a result carries links, dates and coverage only.
	ScopeEvidence = "evidence"
	// ScopeAccounts allows connecting an account to Telegram.
	ScopeAccounts = "accounts"
	// ScopeOwner allows talking to the owner through the owner bot:
	// notify, ask and wait for their messages.
	ScopeOwner = "owner"
)

var (
	// ErrForbidden means the grant does not allow the request.
	ErrForbidden = errors.New("app: not allowed by this grant")
	// ErrNotFound means there is no such job for this caller. A job of
	// another tenant or account is reported the same way.
	ErrNotFound = errors.New("app: not found")
	// ErrNotReady means the job has no result yet.
	ErrNotReady = errors.New("app: no result yet")
)

// Grant is what one caller may do. The transport binds a request to a grant
// from its credential; nothing in a request can choose another.
type Grant struct {
	// Expires, when set, is when the grant stops working.
	Expires time.Time
	// Caps limit this caller's writes, over all its accounts.
	Caps     caps.Limits
	Name     string
	Tenant   string
	Accounts []string // accounts of the tenant this caller may use
	Scopes   []string
	// Sources, when set, lists the only sources this caller may name, in
	// the form ParseSource returns.
	Sources []string
	// Bots lists the bots this caller may talk to, as "@name", or "*" for
	// any bot. An empty list allows none.
	Bots []string
	// ReadChats lists the chats this caller may read, by their id in the
	// chat list, or "*" for any. An empty list allows none.
	ReadChats []string
	// SendTo lists the chats this caller may send to, by their id in the
	// chat list. There is no "any".
	SendTo []string
	// Approve lists the writes that wait for the owner's approval, and
	// ApproveChats, when set, the only chats where they wait.
	Approve      []string `json:",omitempty"`
	ApproveChats []string `json:",omitempty"`
}

// Can reports whether the grant carries a scope.
func (g Grant) Can(scope string) bool {
	for _, s := range g.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

func (g Grant) account(id string) bool {
	for _, a := range g.Accounts {
		if a == id {
			return true
		}
	}
	return false
}

func (g Grant) source(ref string) bool {
	if len(g.Sources) == 0 {
		return true
	}
	for _, s := range g.Sources {
		if s == ref {
			return true
		}
	}
	return false
}

// Scopes are all there are.
var Scopes = []string{ScopeResearch, ScopeJoin, ScopeDeliver, ScopeEvidence, ScopeAccounts, ScopeInteract, ScopeChats, ScopeRead, ScopeFiles, ScopeSend, ScopeMark, ScopeDelete, ScopeContacts, ScopeOrganize, ScopeOwner, ScopeAdmin}

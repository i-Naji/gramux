package app

import (
	"errors"
	"time"
)

// Scopes a grant can carry.
const (
	// ScopeAccounts allows connecting an account to Telegram.
	ScopeAccounts = "accounts"
)

var (
	// ErrForbidden means the grant does not allow the request.
	ErrForbidden = errors.New("app: not allowed by this grant")
	// ErrNotFound means there is no such job for this caller. A job of
	// another tenant or account is reported the same way.
	ErrNotFound = errors.New("app: not found")
)

// Grant is what one caller may do. The transport binds a request to a grant
// from its credential; nothing in a request can choose another.
type Grant struct {
	// Expires, when set, is when the grant stops working.
	Expires  time.Time
	Name     string
	Tenant   string
	Accounts []string // accounts of the tenant this caller may use
	Scopes   []string
	// Bots lists the bots this caller may talk to, as "@name", or "*" for
	// any bot. An empty list allows none.
	Bots []string
	// ReadChats lists the chats this caller may read, by their id in the
	// chat list, or "*" for any. An empty list allows none.
	ReadChats []string
	// SendTo lists the chats this caller may send to, by their id in the
	// chat list. There is no "any".
	SendTo []string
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

// Scopes are all there are.
var Scopes = []string{ScopeAccounts, ScopeInteract, ScopeChats, ScopeRead, ScopeFiles, ScopeSend, ScopeMark, ScopeDelete, ScopeContacts, ScopeOrganize, ScopeAdmin}

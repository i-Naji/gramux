package httpapi

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// AccountStatus is what /admin/status says of one account.
type AccountStatus struct {
	Account    string    `json:"account"`
	Number     int       `json:"number"` // the account's label in /metrics
	Connected  bool      `json:"connected"`
	Since      time.Time `json:"since,omitzero"`
	LastUpdate time.Time `json:"last_update,omitzero"`
	LastError  string    `json:"last_error,omitempty"` // a code, never a message
	FloodWaits int       `json:"flood_waits_last_hour"`
	Reconnects int       `json:"reconnects"`
	ChatList   string    `json:"chat_list,omitempty"`
	// Ended is set while Telegram does not accept the account's login.
	Ended *LoginEnded `json:"login_ended,omitempty"`
}

// LoginEnded says why an account has no login and what its owner can do.
type LoginEnded struct {
	Reason  string    `json:"reason"` // NEVER_SIGNED_IN or Telegram's word
	Since   time.Time `json:"since"`
	Message string    `json:"message"`
	Action  string    `json:"action"`
}

// StatusView is the answer of /admin/status.
type StatusView struct {
	Accounts    []AccountStatus `json:"accounts"`
	OpenActions int             `json:"open_actions"`
	// Accesses are those of the caller's tenant as the service has them.
	Accesses []AccessStatus `json:"accesses,omitempty"`
}

// AccessStatus tells one access apart from an older form of itself.
type AccessStatus struct {
	Name    string    `json:"name"`
	Digest  string    `json:"digest"` // of what it allows
	Expires time.Time `json:"expires_at,omitzero"`
}

// status builds the answer for a caller: its tenant and its accounts only.
func (m *Meter) status(r *http.Request, svc *app.Service, g policy.Grant) (StatusView, error) {
	out := StatusView{Accounts: []AccountStatus{}}
	open, err := svc.OpenActions(r.Context(), g)
	if err != nil {
		return out, err
	}
	out.OpenActions = open
	if m != nil && m.Grants != nil {
		for _, a := range m.Grants() {
			if a.Tenant == g.Tenant {
				out.Accesses = append(out.Accesses, AccessStatus{a.Name, policy.GrantDigest(a), a.Expires})
			}
		}
	}
	for _, id := range g.Accounts {
		a := engine.Account{Tenant: g.Tenant, User: id}
		if !svc.Accounts[a] {
			continue
		}
		s := AccountStatus{Account: id}
		if m != nil {
			m.mu.Lock()
			s.Number = m.account(a).n
			m.mu.Unlock()
			if v, ok := m.view(a); ok {
				s.Connected, s.Since, s.LastUpdate, s.LastError, s.FloodWaits, s.Reconnects = v.up, v.since, v.updated, v.lastError, v.floods, v.reconnects
			}
			if m.ChatList != nil {
				s.ChatList = m.ChatList(r.Context(), a)
			}
			if m.Ended != nil {
				if e := m.Ended(a); e != nil {
					s.Ended = &LoginEnded{Reason: e.Reason, Since: e.Since, Message: e.Message(), Action: e.Advice()}
				}
			}
		}
		out.Accounts = append(out.Accounts, s)
	}
	return out, nil
}

// failures limits the log of failed logins: one line a minute for each
// address, and at most max addresses remembered.
type failures struct {
	mu   sync.Mutex
	last map[string]time.Time
	max  int
}

// first reports whether a failure from addr is the first of its minute.
func (f *failures) first(addr string, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.last == nil {
		f.last = map[string]time.Time{}
	}
	if t, ok := f.last[addr]; ok && now.Sub(t) < time.Minute {
		return false
	}
	if len(f.last) >= f.max {
		for k, t := range f.last {
			if now.Sub(t) >= time.Minute {
				delete(f.last, k)
			}
		}
		if len(f.last) >= f.max {
			return false // the table is full of recent ones
		}
	}
	f.last[addr] = now
	return true
}

// host is the address of a request without its port.
func host(r *http.Request) string {
	h := r.RemoteAddr
	if i := strings.LastIndex(h, ":"); i > 0 {
		h = h[:i]
	}
	return h
}

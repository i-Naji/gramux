package app

import (
	"sync"
	"time"
)

// How many names are remembered, and for how long. A username can change hands.
const (
	maxNames = 5000
	nameLife = time.Hour
)

// names remembers the chats that "me" and usernames stand for.
type names struct {
	mu  sync.Mutex
	of  map[aliasKey]remembered
	now func() time.Time // time.Now when nil
}

func (n *names) clock() time.Time {
	if n.now != nil {
		return n.now()
	}
	return time.Now()
}

// graceLife is how long a name that could not be looked up again, for a reason
// other than that it is gone, goes on standing for its old chat.
const graceLife = 5 * time.Minute

type remembered struct {
	chat string
	at   time.Time
}

// Load returns the chat that a name stood for less than an hour ago.
func (n *names) Load(key aliasKey) (string, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	v, ok := n.of[key]
	return v.chat, ok && n.clock().Sub(v.at) < nameLife
}

// Store remembers it. When there are too many, the old ones go, or if none is
// old, any.
func (n *names) Store(key aliasKey, chat string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.of == nil {
		n.of = map[aliasKey]remembered{}
	}
	if _, there := n.of[key]; !there && len(n.of) >= maxNames {
		for k, v := range n.of {
			if n.clock().Sub(v.at) >= nameLife {
				delete(n.of, k)
			}
		}
		for k := range n.of {
			if len(n.of) < maxNames {
				break
			}
			delete(n.of, k)
		}
	}
	n.of[key] = remembered{chat, n.clock()}
}

// Delete forgets it.
func (n *names) Delete(key aliasKey) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.of, key)
}

// Hold keeps the old chat of a name whose lookup failed, for graceLife more.
// It reports whether there was one.
func (n *names) Hold(key aliasKey) (string, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	v, ok := n.of[key]
	if !ok {
		return "", false
	}
	v.at = n.clock().Add(graceLife - nameLife)
	n.of[key] = v
	return v.chat, true
}

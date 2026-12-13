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
	mu sync.Mutex
	of map[aliasKey]remembered
}

type remembered struct {
	chat string
	at   time.Time
}

// Load returns the chat that a name stood for less than an hour ago.
func (n *names) Load(key aliasKey) (string, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	v, ok := n.of[key]
	return v.chat, ok && time.Since(v.at) < nameLife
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
			if time.Since(v.at) >= nameLife {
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
	n.of[key] = remembered{chat, time.Now()}
}

// Delete forgets it.
func (n *names) Delete(key aliasKey) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.of, key)
}

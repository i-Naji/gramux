package access

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/policy"
)

// Lists are chats by what an access does with them.
type Lists struct{ Read, Send []string }

// Empty reports whether l names no chat.
func (l Lists) Empty() bool { return len(l.Read)+len(l.Send) == 0 }

// Change adds to an access or takes from it. What it does not name stays as it
// is: the expiry, the limits, approvals, bots, sources and the other scopes.
type Change struct {
	Allow, Remove  Lists // "*" is the entry for every chat
	Block, Unblock Lists
	Files          bool // allow downloading from the chats it reads
	RemoveFiles    bool
}

// Apply returns t with c made. The scopes follow the lists: an access that may
// read some chat has read, one that may send somewhere has send, and one with
// no chat left to read can download nothing either. A block always wins, and
// only Unblock ends one: allowing a blocked chat is refused. The result is
// checked again with the whole configuration before it is written.
func (c Change) Apply(t config.Token) (config.Token, error) {
	if IsOwner(t) {
		return t, errors.New("this is the owner's access, which connects accounts; agents get their own")
	}
	for _, l := range []struct {
		chats []string
		every bool
	}{{c.Allow.Read, true}, {c.Allow.Send, true}, {c.Remove.Read, true}, {c.Remove.Send, true},
		{c.Block.Read, false}, {c.Block.Send, false}, {c.Unblock.Read, false}, {c.Unblock.Send, false}} {
		for _, chat := range l.chats {
			if chat == policy.Every && !l.every {
				return t, errors.New("a block names chats; to take every chat away, remove all")
			}
			if err := checkChat(chat); err != nil {
				return t, err
			}
		}
	}
	for _, l := range []struct {
		what         string
		allow, block []string
	}{{"read", c.Allow.Read, without(t.ReadBlocks, c.Unblock.Read...)}, {"send", c.Allow.Send, without(t.SendBlocks, c.Unblock.Send...)}} {
		if bad := both(l.allow, l.block); len(bad) > 0 {
			return t, fmt.Errorf("%s is blocked, and a block always wins; first: gramux access unblock %s %s %s", strings.Join(bad, ", "), t.Name, l.what, strings.Join(bad, " "))
		}
	}
	out := t
	out.Scopes = slices.Clone(t.Scopes)
	out.ReadChats = with(without(t.ReadChats, c.Remove.Read...), c.Allow.Read)
	out.SendTo = with(without(t.SendTo, c.Remove.Send...), c.Allow.Send)
	// What it was allowed stays under a block, and counts again without it.
	out.ReadBlocks = with(without(t.ReadBlocks, c.Unblock.Read...), c.Block.Read)
	out.SendBlocks = with(without(t.SendBlocks, c.Unblock.Send...), c.Block.Send)
	add := func(s string) {
		if !slices.Contains(out.Scopes, s) {
			out.Scopes = append(out.Scopes, s)
		}
	}
	drop := func(s string) { out.Scopes = slices.DeleteFunc(out.Scopes, func(x string) bool { return x == s }) }
	if len(c.Allow.Read) > 0 {
		// Not chats: listing every chat is its own permission, and an access
		// made without it stays without it.
		add(policy.ScopeRead)
	}
	if len(c.Allow.Send) > 0 {
		add(policy.ScopeSend)
	}
	if c.Files {
		if len(out.ReadChats) == 0 {
			return t, errors.New("downloading files goes with chats it may read, and it reads none")
		}
		add(policy.ScopeFiles)
	}
	if c.RemoveFiles {
		drop(policy.ScopeFiles)
	}
	// What works on the chats it reads, or sends to, goes with the last of them.
	if len(out.ReadChats) == 0 {
		for _, s := range []string{policy.ScopeRead, policy.ScopeFiles, policy.ScopeMark, policy.ScopeOrganize} {
			drop(s)
		}
	}
	if len(out.SendTo) == 0 {
		drop(policy.ScopeSend)
		drop(policy.ScopeDelete)
	}
	if len(out.Scopes) == 0 {
		return t, fmt.Errorf("that would leave it able to do nothing; to end it: gramux access revoke %s", t.Name)
	}
	return out, nil
}

// Open are those of the chats that an entry for many chats, every chat or a
// folder, may still take in at list, unless a block names them.
func Open(chats, list, blocks []string) []string {
	if !slices.ContainsFunc(list, func(c string) bool { return c == policy.Every || policy.IsFolder(c) }) {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(chats), func(c string) bool { return c == policy.Every || has(blocks, c) })
}

// Missing are those of the chats that are not on list.
func Missing(chats, list []string) []string {
	return slices.DeleteFunc(slices.Clone(chats), func(c string) bool { return has(list, c) })
}

// both are the entries of a that b has as well.
func both(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(c string) bool { return !has(b, c) })
}

// has reports whether a list has an entry, as the service compares them.
func has(list []string, c string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return policy.AliasKey(x) == policy.AliasKey(c) })
}

// with is a new list that has the chats too, each once.
func with(list, chats []string) []string {
	out := slices.Clone(list)
	for _, c := range chats {
		if !has(out, c) {
			out = append(out, c)
		}
	}
	return out
}

func without(list []string, chats ...string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(x string) bool { return has(chats, x) })
}

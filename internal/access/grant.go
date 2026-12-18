package access

import (
	"errors"
	"slices"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/policy"
)

// Change adds to an access or takes from it. What it does not name stays as it
// is: the expiry, the limits, approvals, bots, sources and the other scopes.
type Change struct {
	ReadChats, SendTo         []string // chats to add; "*" is every chat
	ReadExcept, SendExcept    []string // chats to keep out of reach from now on
	Files                     bool     // add downloading from the chats it reads
	DropReadChats, DropSendTo []string // chats to take away
	DropFiles                 bool     // take downloading away
}

// Empty reports whether c changes nothing.
func (c Change) Empty() bool {
	return len(c.ReadChats)+len(c.SendTo)+len(c.ReadExcept)+len(c.SendExcept)+len(c.DropReadChats)+len(c.DropSendTo) == 0 && !c.Files && !c.DropFiles
}

// Apply returns t with c made. The scopes follow the lists: an access that may
// read some chat has read, one that may send somewhere has send, and one with
// no chat left to read can download nothing either. A chat that is taken away
// from an access to every chat, or to a folder, becomes an exception, and one
// that is given is no exception any more. The result is checked again with the
// whole configuration before it is written.
func (c Change) Apply(t config.Token) (config.Token, error) {
	if IsOwner(t) {
		return t, errors.New("this is the owner's access, which connects accounts; agents get their own")
	}
	for _, l := range []struct {
		what  string
		chats []string
		star  bool
	}{{"read chats", c.ReadChats, true}, {"send recipients", c.SendTo, true}, {"exceptions", c.ReadExcept, false}, {"exceptions", c.SendExcept, false},
		{"read chats", c.DropReadChats, true}, {"send recipients", c.DropSendTo, true}} {
		if err := checkChats(l.what, l.chats, l.star); err != nil {
			return t, err
		}
	}
	out := t
	out.Scopes = slices.Clone(t.Scopes)
	out.ReadChats, out.ReadExcept = changed(t.ReadChats, t.ReadExcept, c.ReadChats, c.ReadExcept, c.DropReadChats)
	out.SendTo, out.SendExcept = changed(t.SendTo, t.SendExcept, c.SendTo, c.SendExcept, c.DropSendTo)
	if len(c.ReadExcept) > 0 && len(out.ReadChats) == 0 || len(c.SendExcept) > 0 && len(out.SendTo) == 0 {
		return t, errors.New("exceptions go with chats it may read or send to, and none would be left")
	}
	add := func(s string) {
		if !slices.Contains(out.Scopes, s) {
			out.Scopes = append(out.Scopes, s)
		}
	}
	drop := func(s string) { out.Scopes = slices.DeleteFunc(out.Scopes, func(x string) bool { return x == s }) }
	if len(c.ReadChats) > 0 {
		// Not chats: listing every chat is its own permission, and an access
		// made without it stays without it.
		add(policy.ScopeRead)
	}
	if len(c.SendTo) > 0 {
		add(policy.ScopeSend)
	}
	if c.Files {
		if len(out.ReadChats) == 0 {
			return t, errors.New("downloading files goes with chats it may read; add some with --chats")
		}
		add(policy.ScopeFiles)
	}
	if c.DropFiles {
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
		return t, errors.New("that would leave the access able to do nothing; revoke it instead")
	}
	return out, nil
}

// Unlisted are the chats to take away that t names nowhere. If one of its
// names, such as @alice, stands for such a chat, it still reaches it.
func (c Change) Unlisted(t config.Token) []string {
	var out []string
	for _, l := range []struct{ drop, list, except []string }{{c.DropReadChats, t.ReadChats, t.ReadExcept}, {c.DropSendTo, t.SendTo, t.SendExcept}} {
		for _, d := range l.drop {
			if !has(l.list, d) && !has(l.except, d) && !wide(l.list) && !has(out, d) {
				out = append(out, d)
			}
		}
	}
	return out
}

// changed is a list and its exceptions after chats were given, made exceptions
// and taken away, in that order.
func changed(list, except, give, keepOut, take []string) ([]string, []string) {
	list, except = slices.Clone(list), slices.Clone(except)
	for _, c := range give {
		except = without(except, c)
		switch {
		case c == policy.Every:
			list = []string{policy.Every} // which stands alone
		case !has(list, policy.Every) && !has(list, c):
			list = append(list, c)
		}
	}
	for _, c := range keepOut {
		if list = without(list, c); !has(except, c) {
			except = append(except, c)
		}
	}
	for _, c := range take {
		// What stands for many chats may still take this one in.
		if list = without(list, c); c != policy.Every && wide(list) && !has(except, c) {
			except = append(except, c)
		}
	}
	if len(list) == 0 {
		except = nil
	}
	return list, except
}

// wide reports whether a list has an entry that stands for many chats.
func wide(list []string) bool {
	return slices.ContainsFunc(list, func(c string) bool { return c == policy.Every || policy.IsFolder(c) })
}

// has reports whether a list has an entry, as the service compares them.
func has(list []string, c string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return policy.AliasKey(x) == policy.AliasKey(c) })
}

func without(list []string, c string) []string {
	return slices.DeleteFunc(list, func(x string) bool { return policy.AliasKey(x) == policy.AliasKey(c) })
}

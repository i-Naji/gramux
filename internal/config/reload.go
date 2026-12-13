package config

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
)

// Checked reports whether c came from Load or Parse, which check it.
func (c *Config) Checked() bool { return c.grants != nil }

// WithAccesses is c with the accesses of next: the tokens, and which of them
// remote clients are offered and may approve in their own client. An access
// that uses something c does not have, such as a new account, cannot use it.
func (c *Config) WithAccesses(next *Config) *Config {
	out := *c
	out.Tokens, out.grants = next.Tokens, next.grants
	if c.OAuth != nil {
		o := OAuth{Issuer: c.OAuth.Issuer}
		if next.OAuth != nil {
			o.Accesses, o.offered = next.OAuth.Accesses, next.OAuth.offered
		}
		out.OAuth = &o
	}
	if c.Approvals != nil {
		a := *c.Approvals
		a.Elicit = nil
		if next.Approvals != nil {
			a.Elicit = next.Approvals.Elicit
		}
		out.Approvals = &a
	}
	return &out
}

// NeedsRestart names the settings in which next differs from c besides its
// accesses, as they are called in the file.
func (c *Config) NeedsRestart(next *Config) []string {
	// With the accesses of next both differ only in the rest.
	old, now := reflect.ValueOf(*c.WithAccesses(next)), reflect.ValueOf(*next)
	var out []string
	for i := range old.NumField() {
		f := old.Type().Field(i)
		if !f.IsExported() {
			continue
		}
		a, err1 := json.Marshal(old.Field(i).Interface())
		b, err2 := json.Marshal(now.Field(i).Interface())
		if err1 != nil || err2 != nil || !bytes.Equal(a, b) {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// AccessChanges names the accesses, as tenant/name, that next has and c has
// not, those that are not the same in both, and those that only c has. One
// with a new token has changed.
func (c *Config) AccessChanges(next *Config) (added, changed, removed []string) {
	entry := func(t Token) (string, string) {
		raw, _ := json.Marshal(t)
		return t.Tenant + "/" + t.Name, string(raw)
	}
	old := map[string]string{}
	for _, t := range c.Tokens {
		name, raw := entry(t)
		old[name] = raw
	}
	for _, t := range next.Tokens {
		name, raw := entry(t)
		if was, ok := old[name]; !ok {
			added = append(added, name)
		} else if was != raw {
			changed = append(changed, name)
		}
		delete(old, name)
	}
	for name := range old {
		removed = append(removed, name)
	}
	slices.Sort(added)
	slices.Sort(changed)
	slices.Sort(removed)
	return added, changed, removed
}

// ListChanges names the lists of accesses that are not the same in next.
func (c *Config) ListChanges(next *Config) []string {
	was, is := c.WithAccesses(c), c.WithAccesses(next)
	var out []string
	if is.Approvals != nil && !slices.Equal(was.Approvals.Elicit, is.Approvals.Elicit) {
		out = append(out, "approvals.elicit")
	}
	if is.OAuth != nil && !slices.Equal(was.OAuth.Accesses, is.OAuth.Accesses) {
		out = append(out, "oauth.accesses")
	}
	return out
}

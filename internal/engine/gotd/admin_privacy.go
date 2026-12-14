package gotd

import (
	"context"
	"fmt"

	"github.com/gotd/td/tg"
	"github.com/i-Naji/gramux/internal/chats"
	"github.com/i-Naji/gramux/internal/engine"
)

// privacyKeys are the settings privacy reads and changes, by name.
var privacyKeys = map[string]func() tg.InputPrivacyKeyClass{
	"last_seen":      func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyStatusTimestamp{} },
	"phone_number":   func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyPhoneNumber{} },
	"profile_photo":  func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyProfilePhoto{} },
	"bio":            func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyAbout{} },
	"forwards":       func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyForwards{} },
	"calls":          func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyPhoneCall{} },
	"groups":         func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyChatInvite{} },
	"voice_messages": func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyVoiceMessages{} },
	"birthday":       func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyBirthday{} },
	"find_by_phone":  func() tg.InputPrivacyKeyClass { return &tg.InputPrivacyKeyAddedByPhone{} },
}

// PrivacyKeys are the names of the settings privacy handles.
func PrivacyKeys() []string {
	out := make([]string, 0, len(privacyKeys))
	for k := range privacyKeys {
		out = append(out, k)
	}
	return out
}

// privacyRules is a setting taken apart: its base, its exceptions, and
// what Gramux does not change, kept as it is.
type privacyRules struct {
	base                  string // everybody, contacts, nobody
	allowUsers, denyUsers []int64
	allowChats, denyChats []int64
	kept                  []tg.PrivacyRuleClass
}

func parseRules(rules []tg.PrivacyRuleClass) privacyRules {
	p := privacyRules{base: "nobody"}
	for _, r := range rules {
		switch v := r.(type) {
		case *tg.PrivacyValueAllowAll:
			p.base = "everybody"
		case *tg.PrivacyValueAllowContacts:
			p.base = "contacts"
		case *tg.PrivacyValueDisallowAll:
			p.base = "nobody"
		case *tg.PrivacyValueAllowUsers:
			p.allowUsers = append(p.allowUsers, v.Users...)
		case *tg.PrivacyValueDisallowUsers:
			p.denyUsers = append(p.denyUsers, v.Users...)
		case *tg.PrivacyValueAllowChatParticipants:
			p.allowChats = append(p.allowChats, v.Chats...)
		case *tg.PrivacyValueDisallowChatParticipants:
			p.denyChats = append(p.denyChats, v.Chats...)
		default:
			p.kept = append(p.kept, r)
		}
	}
	return p
}

func (e *Engine) privacyList(ctx context.Context, c *Client, op engine.AdminOp) (engine.AdminResult, error) {
	keys := PrivacyKeys()
	if op.Key != "" {
		keys = []string{op.Key}
	}
	out := engine.AdminResult{Done: "listed", Items: []engine.AdminItem{}}
	for _, k := range keys {
		mk, ok := privacyKeys[k]
		if !ok {
			return engine.AdminResult{}, fmt.Errorf("%w: no privacy setting %q", engine.ErrRejected, k)
		}
		res, err := c.API.AccountGetPrivacy(ctx, mk())
		if err != nil {
			return engine.AdminResult{}, classify(err)
		}
		_ = c.remember(ctx, index(res.Users, res.Chats))
		p := parseRules(res.Rules)
		detail := fmt.Sprintf("allowed: %d people, %d groups; not allowed: %d people, %d groups", len(p.allowUsers), len(p.allowChats), len(p.denyUsers), len(p.denyChats))
		if len(p.kept) > 0 {
			detail += fmt.Sprintf("; %d other rules", len(p.kept))
		}
		out.Items = append(out.Items, engine.AdminItem{ID: k, Role: p.base, Detail: detail})
	}
	return out, nil
}

// privacySet changes a setting as a diff: what the call names changes,
// every other rule stays.
func (e *Engine) privacySet(ctx context.Context, c *Client, op engine.AdminOp) (engine.AdminResult, error) {
	mk, ok := privacyKeys[op.Key]
	if !ok {
		return engine.AdminResult{}, fmt.Errorf("%w: no privacy setting %q", engine.ErrRejected, op.Key)
	}
	res, err := c.API.AccountGetPrivacy(ctx, mk())
	if err != nil {
		return engine.AdminResult{}, classify(err)
	}
	if err := c.remember(ctx, index(res.Users, res.Chats)); err != nil {
		return engine.AdminResult{}, err
	}
	p, err := applyPrivacy(parseRules(res.Rules), op)
	if err != nil {
		return engine.AdminResult{}, err
	}
	users := func(ids []int64) ([]tg.InputUserClass, error) {
		var out []tg.InputUserClass
		for _, id := range ids {
			u, err := c.person(ctx, chatID(chats.User, id))
			if err != nil {
				return nil, err
			}
			out = append(out, u)
		}
		return out, nil
	}
	var rules []tg.InputPrivacyRuleClass
	if len(p.allowUsers) > 0 {
		in, err := users(p.allowUsers)
		if err != nil {
			return engine.AdminResult{}, err
		}
		rules = append(rules, &tg.InputPrivacyValueAllowUsers{Users: in})
	}
	if len(p.denyUsers) > 0 {
		in, err := users(p.denyUsers)
		if err != nil {
			return engine.AdminResult{}, err
		}
		rules = append(rules, &tg.InputPrivacyValueDisallowUsers{Users: in})
	}
	if len(p.allowChats) > 0 {
		rules = append(rules, &tg.InputPrivacyValueAllowChatParticipants{Chats: p.allowChats})
	}
	if len(p.denyChats) > 0 {
		rules = append(rules, &tg.InputPrivacyValueDisallowChatParticipants{Chats: p.denyChats})
	}
	for _, r := range p.kept {
		switch r.(type) {
		case *tg.PrivacyValueAllowCloseFriends:
			rules = append(rules, &tg.InputPrivacyValueAllowCloseFriends{})
		case *tg.PrivacyValueAllowPremium:
			rules = append(rules, &tg.InputPrivacyValueAllowPremium{})
		case *tg.PrivacyValueAllowBots:
			rules = append(rules, &tg.InputPrivacyValueAllowBots{})
		case *tg.PrivacyValueDisallowBots:
			rules = append(rules, &tg.InputPrivacyValueDisallowBots{})
		case *tg.PrivacyValueDisallowContacts:
			rules = append(rules, &tg.InputPrivacyValueDisallowContacts{})
		}
	}
	switch p.base {
	case "everybody":
		rules = append(rules, &tg.InputPrivacyValueAllowAll{})
	case "contacts":
		rules = append(rules, &tg.InputPrivacyValueAllowContacts{})
	case "nobody":
		rules = append(rules, &tg.InputPrivacyValueDisallowAll{})
	default:
		return engine.AdminResult{}, fmt.Errorf("%w: value is everybody, contacts or nobody", engine.ErrRejected)
	}
	_, err = c.API.AccountSetPrivacy(ctx, &tg.AccountSetPrivacyRequest{Key: mk(), Rules: rules})
	return engine.AdminResult{Done: "set"}, classify(err)
}

// applyPrivacy changes a setting as an operation says: its base when Value
// is set, and only the exceptions it names.
func applyPrivacy(p privacyRules, op engine.AdminOp) (privacyRules, error) {
	if op.Value != "" {
		p.base = op.Value
	}
	drop := func(list []int64, id int64) []int64 {
		out := list[:0:0]
		for _, v := range list {
			if v != id {
				out = append(out, v)
			}
		}
		return out
	}
	apply := func(ids []string, allow, clear bool) error {
		for _, id := range ids {
			space, n, err := ParseChatID(id)
			if err != nil {
				return fmt.Errorf("%w: %q is not a chat id", engine.ErrRejected, id)
			}
			if space == "user" {
				p.allowUsers, p.denyUsers = drop(p.allowUsers, n), drop(p.denyUsers, n)
				if !clear && allow {
					p.allowUsers = append(p.allowUsers, n)
				} else if !clear {
					p.denyUsers = append(p.denyUsers, n)
				}
				continue
			}
			p.allowChats, p.denyChats = drop(p.allowChats, n), drop(p.denyChats, n)
			if !clear && allow {
				p.allowChats = append(p.allowChats, n)
			} else if !clear {
				p.denyChats = append(p.denyChats, n)
			}
		}
		return nil
	}
	if err := apply(op.Allow, true, false); err != nil {
		return p, err
	}
	if err := apply(op.Disallow, false, false); err != nil {
		return p, err
	}
	if err := apply(op.Clear, false, true); err != nil {
		return p, err
	}
	return p, nil
}

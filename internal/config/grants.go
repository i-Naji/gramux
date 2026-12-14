package config

import (
	"encoding/json"
	"errors"
	"github.com/i-Naji/gramux/internal/caps"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// Approvals configures approval cards.
type Approvals struct {
	// Bot is the bot account that posts the cards, or one for each tenant.
	Bot TenantBots `json:"bot,omitempty"`
	// Elicit lists accesses, as name or tenant/name, whose client at
	// /mcp/session may ask the person to approve in the client itself,
	// besides the card. Only for clients a person answers: an agent harness
	// that accepts by itself would approve everything. A remote client that
	// connected with OAuth never may, whatever access it was given.
	Elicit Elicit `json:"elicit,omitempty"`
	// Via "saved_messages" posts the cards of user accounts to their own
	// Saved Messages, answered by replying ok or no, with no bot needed.
	Via string `json:"via,omitempty"`
	// Minutes a card waits before it counts as denied; 0 means 10.
	Minutes int `json:"minutes,omitempty"`
}

// Elicit is a list of accesses.
type Elicit []string

// UnmarshalJSON says what became of the switch that this used to be.
func (e *Elicit) UnmarshalJSON(raw []byte) error {
	var on bool
	if json.Unmarshal(raw, &on) == nil {
		return errors.New(`approvals.elicit is a list of accesses now, such as ["claude"]: name those whose client a person sits at, or leave it out`)
	}
	return json.Unmarshal(raw, (*[]string)(e))
}

// Elicits reports whether the client of a caller may ask the person to approve.
func (c *Config) Elicits(p policy.Principal) bool {
	if c.Approvals == nil || !strings.HasPrefix(p.Credential, StaticCredential) {
		return false
	}
	return slices.ContainsFunc(c.Approvals.Elicit, func(name string) bool {
		return name == p.Access || name == p.Tenant+"/"+p.Access
	})
}

// Grants are the grants of all accesses.
func (c *Config) Grants() []policy.Grant {
	var out []policy.Grant
	for _, t := range c.Tokens {
		if p, ok := c.holder(t.SHA256); ok {
			out = append(out, p.Grant)
		}
	}
	return out
}

// ApprovalActions are the writes approval can gate.
var ApprovalActions = policy.Classes

// Caps limit an account's writes. JitterSeconds, when set, waits a random
// time up to it before each message the account sends.
type Caps struct {
	caps.Limits
	JitterSeconds float64 `json:"jitter_seconds,omitempty"`
}

// DefaultCaps apply to a user account when the config sets none: generous
// for an assistant, well short of what gets an account limited.
var DefaultCaps = Caps{Limits: caps.Limits{PerHour: 60, PerDay: 300, NewPerDay: 20, Deletes: 100}}

// AccountCaps are the caps of each account. A bot has none unless it sets
// its own.
func (c *Config) AccountCaps() map[engine.Account]Caps {
	out := map[engine.Account]Caps{}
	for _, a := range c.AccountList {
		key := engine.Account{Tenant: a.Tenant, User: a.ID}
		switch {
		case a.Caps != nil:
			out[key] = *a.Caps
		case a.IsBot():
		case c.Caps != nil:
			out[key] = *c.Caps
		default:
			out[key] = DefaultCaps
		}
	}
	return out
}

// OAuthAccesses are the accesses that a remote client may be given, as they
// are configured, in order. One that has expired is among them.
func (c *Config) OAuthAccesses() []policy.Principal {
	if c.OAuth == nil {
		return nil
	}
	var out []policy.Principal
	for _, hash := range c.OAuth.offered {
		if p, ok := c.holder(hash); ok {
			out = append(out, p)
		}
	}
	return out
}

// ApprovalBot is the account that posts a tenant's approval cards, if any.
func (c *Config) ApprovalBot(tenant string) (engine.Account, bool) {
	if c.Approvals != nil {
		if bot, ok := c.botOf(c.Approvals.Bot, tenant); ok {
			return bot, true
		}
	}
	return c.botOf(c.OwnerBots, tenant)
}

// ApprovalsInSaved says approval cards go to Saved Messages.
func (c *Config) ApprovalsInSaved() bool {
	return c.Approvals != nil && c.Approvals.Via == "saved_messages"
}

// ApprovalWindow is how long a card waits.
func (c *Config) ApprovalWindow() time.Duration {
	if c.Approvals == nil || c.Approvals.Minutes <= 0 {
		return 10 * time.Minute
	}
	return time.Duration(c.Approvals.Minutes) * time.Minute
}

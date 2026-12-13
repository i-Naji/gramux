package config

import (
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/maintain"
)

// Retention is how many days the service keeps what is over. A field that is not
// set has its default, and 0 keeps for ever.
type Retention struct {
	Jobs          *int `json:"jobs_days,omitempty"`           // 30, after they finished
	Approvals     *int `json:"approvals_days,omitempty"`      // 90
	OAuthRequests *int `json:"oauth_requests_days,omitempty"` // 1
	BotEvents     *int `json:"bot_events_days,omitempty"`     // 90
	BotMessages   *int `json:"bot_messages_days,omitempty"`   // 90
	Audit         *int `json:"audit_days,omitempty"`          // 90
	Actions       *int `json:"actions_days,omitempty"`        // 30
	Files         *int `json:"files_days,omitempty"`          // 30, downloads and exports
	// FilesMB is how much the downloads and exports of one account may take.
	FilesMB *int `json:"files_mb,omitempty"` // 5120
}

// checkRetention refuses values out of range, and one that is said twice.
func (c *Config) checkRetention() error {
	if c.Retention == nil {
		return nil
	}
	v := reflect.ValueOf(*c.Retention)
	for i := range v.NumField() {
		name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")
		most := 3650
		if name == "files_mb" {
			most = 1 << 30
		}
		if p := v.Field(i).Interface().(*int); p != nil && (*p < 0 || *p > most) {
			return fmt.Errorf("retention.%s must be 0 (for ever) or 1..%d", name, most)
		}
	}
	for old, twice := range map[string]bool{"action_retention_days": c.ActionDays > 0 && c.Retention.Actions != nil,
		"bot_retention_days": c.BotDays > 0 && c.Retention.BotMessages != nil, "audit_retention_days": c.AuditDays > 0 && c.Retention.Audit != nil} {
		if twice {
			return fmt.Errorf("%s and retention say the same thing: remove %s", old, old)
		}
	}
	return nil
}

// Keep is the retention with its defaults.
func (c *Config) Keep() maintain.Retention {
	r := Retention{}
	if c.Retention != nil {
		r = *c.Retention
	}
	days := func(set *int, old, byDefault int) time.Duration {
		switch {
		case set != nil:
			byDefault = *set
		case old > 0:
			byDefault = old
		}
		return time.Duration(byDefault) * 24 * time.Hour
	}
	mb := 5 << 10
	if r.FilesMB != nil {
		mb = *r.FilesMB
	}
	return maintain.Retention{Jobs: days(r.Jobs, 0, 30), Approvals: days(r.Approvals, 0, 90), OAuthRequests: days(r.OAuthRequests, 0, 1),
		BotEvents: days(r.BotEvents, 0, 90), BotMessages: days(r.BotMessages, c.BotDays, 90), Audit: days(r.Audit, c.AuditDays, 90),
		Actions: days(r.Actions, c.ActionDays, 30), Files: days(r.Files, 0, 30), FilesBytes: int64(mb) << 20, FilesDir: c.FilesDir()}
}

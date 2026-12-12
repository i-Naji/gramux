package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/audit"
	"github.com/i-Naji/gramux/internal/engine"
)

// audited are the use cases that change something on Telegram or write on
// the service host. Every call of one is audited; any other call is
// audited only when it is refused.
var audited = map[string]bool{
	"album send": true, "card send": true, "chat delete": true, "chat edit": true, "chat forward": true,
	"chat mark": true, "chat organize": true, "chat react": true, "chat send file": true, "chat send": true,
	"draft clear": true, "draft save": true, "inline send": true, "join": true, "message pin": true,
	"poll close": true, "poll send": true, "poll vote": true, "scheduled change": true, "table send": true,
	"unpin all": true, "file download": true, "profile photo download": true, "chat export": true,
	"bot send": true, "bot start": true, "bot press": true, "research start": true, "research cancel": true,
	"commands set": true, "approval requested": true, "approval approved": true, "approval denied": true,
	"approval expired": true, "owner notify": true, "owner ask": true, "owner status": true, "inline answer": true, "join decide": true,
}

// Audited reports whether every call of a use case is audited.
func Audited(what string) bool { return audited[what] }

// audit records a call when it is a write or was refused. A failure to
// record is logged: the call itself has already happened.
func (s *Service) audit(what string, g Grant, a engine.Account, err error, attrs ...any) {
	if s.Audit == nil {
		return
	}
	err = orPanic(err) // research is audited without a log line of record
	outcome := Code(err)
	if !audited[what] && outcome != "forbidden" {
		return
	}
	e := audit.Entry{Tenant: g.Tenant, Account: a.User, Caller: g.Name, Action: what, Outcome: outcome}
	var ids []string
	for i := 0; i+1 < len(attrs); i += 2 {
		k, v := attrs[i], fmt.Sprint(attrs[i+1])
		switch k {
		case "state":
			if err == nil && v != "" {
				e.Outcome = v
			}
		case "chat", "bot", "source":
			if e.Target == "" && v != "" {
				e.Target = v
			}
		case "action":
			e.ActionID = v
		case "sent", "message":
			if v != "" && v != "0" {
				ids = append(ids, v)
			}
		}
	}
	var part *PartlySent
	if errors.As(err, &part) {
		e.Reason, ids = part.count(), nil
		for _, id := range part.Sent {
			if id != 0 {
				ids = append(ids, strconv.Itoa(id))
			}
		}
	}
	e.MessageIDs = strings.Join(ids, ",")
	var refused *engine.Refusal
	if errors.As(err, &refused) {
		e.Reason = refused.Reason
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if rerr := s.Audit.Record(ctx, e); rerr != nil && s.Log != nil {
		s.Log.Error("audit", "what", what, "caller", g.Name, "err", rerr)
	}
}

// AuditQuery selects a caller's own audit entries.
type AuditQuery struct {
	Account    string
	Since      time.Time
	DeniedOnly bool
	Limit      int
}

// AuditView is a page of the audit log.
type AuditView struct {
	Entries []audit.Entry `json:"entries"`
}

// AuditOwn returns what the caller itself did and was refused, newest
// first. A caller never sees another's entries.
func (s *Service) AuditOwn(ctx context.Context, g Grant, q AuditQuery) (AuditView, error) {
	if s.Audit == nil {
		return AuditView{}, ErrUnsupported
	}
	if q.Account != "" && !g.account(q.Account) {
		return AuditView{}, ErrForbidden
	}
	if q.Limit < 0 || q.Limit > 200 {
		return AuditView{}, bad("limit", "is 1 to 200; default 50")
	}
	list, err := s.Audit.List(ctx, audit.Query{Tenant: g.Tenant, Caller: g.Name, Account: q.Account, Since: q.Since,
		DeniedOnly: q.DeniedOnly, Limit: q.Limit})
	if err != nil {
		return AuditView{}, err
	}
	for i := range list {
		list[i].Tenant = "" // the caller's own
	}
	return AuditView{Entries: list}, nil
}

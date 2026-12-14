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
	"github.com/i-Naji/gramux/internal/policy"
)

// audit records a call when it is a write or was refused. A failure to
// record is logged: the call itself has already happened.
func (s *Service) audit(what string, g policy.Grant, a engine.Account, err error, attrs ...any) {
	if s.Audit == nil {
		return
	}
	err = orPanic(err) // research is audited without a log line of record
	outcome := Code(err)
	if !Audited(what) && outcome != "forbidden" {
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
		case "note": // what is left of an operation that stopped half way
			e.Reason = v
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
func (s *Service) AuditOwn(ctx context.Context, g policy.Grant, q AuditQuery) (AuditView, error) {
	if s.Audit == nil {
		return AuditView{}, ErrUnsupported
	}
	if q.Account != "" && !g.Account(q.Account) {
		return AuditView{}, policy.ErrForbidden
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

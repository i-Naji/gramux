package app

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/policy"
)

// Reloaded says what reading the configuration again changed. Accesses are
// named tenant/name.
type Reloaded struct {
	File    string   `json:"file"` // that was read
	Added   []string `json:"added,omitempty"`
	Changed []string `json:"changed,omitempty"`
	Removed []string `json:"removed,omitempty"`
	// Elsewhere counts the accesses of other tenants among them, which are not
	// named.
	Elsewhere int `json:"in_other_tenants,omitempty"`
	// Lists names the lists of accesses that changed: oauth.accesses and
	// approvals.elicit.
	Lists []string `json:"changed_lists,omitempty"`
	// What was ended because its access is gone or changed.
	Clients   int `json:"remote_clients_ended"`
	Sessions  int `json:"sessions_closed"`
	Approvals int `json:"approvals_ended"`
	Jobs      int `json:"jobs_ended"`
	// Restart names the settings that changed too and count only after the
	// service is started again.
	Restart []string `json:"needs_restart,omitempty"`
	// Problem says what could not be ended. The new accesses count all the
	// same, and nothing more is done for an old one.
	Problem string `json:"problem,omitempty"`
}

// ReloadAccesses reads the configuration file again and puts its accesses in
// the place of those that count now. It is an owner's call.
func (s *Service) ReloadAccesses(ctx context.Context, g policy.Grant) (Reloaded, error) {
	if !g.Can(policy.ScopeAccounts) {
		return Reloaded{}, policy.ErrForbidden
	}
	if s.Reload == nil {
		return Reloaded{}, ErrUnsupported
	}
	r, err := s.Reload(ctx)
	for _, names := range []*[]string{&r.Added, &r.Changed, &r.Removed} {
		all := len(*names)
		*names = slices.DeleteFunc(*names, func(name string) bool { return !strings.HasPrefix(name, g.Tenant+"/") })
		r.Elsewhere += all - len(*names)
	}
	return r, err
}

// Stands reports whether a caller's access is still what it was when the
// caller was let in. The error is ErrAccessEnded if not.
func (s *Service) Stands(ctx context.Context, p policy.Principal) error {
	return stands(ctx, s.Authority, p.Tenant, p.Credential, policy.GrantDigest(p.Grant))
}

// EndLeftBehind ends the approvals and jobs that wait for an access which is
// gone or changed. What is being carried out stops at its next step, which
// asks for itself. One whose access cannot be looked up is left to that too.
func (s *Service) EndLeftBehind(ctx context.Context) (approvals, waiting int, err error) {
	var errs []error
	ended := func(tenant, credential, digest string) bool {
		err := stands(ctx, s.Authority, tenant, credential, digest)
		if err != nil && !errors.Is(err, policy.ErrAccessEnded) {
			errs = append(errs, err)
		}
		return errors.Is(err, policy.ErrAccessEnded)
	}
	if s.Jobs != nil {
		list, err := s.Jobs.Unfinished(ctx)
		errs = append(errs, err)
		for _, j := range list {
			if !ended(j.Tenant, j.Credential, j.GrantDigest) {
				continue
			}
			done, err := s.Jobs.Stop(ctx, j.ID, jobs.Failed, whyEnded(j.Credential), func(tx *sql.Tx) error { return dropDelivery(ctx, tx, j.ID) })
			errs = append(errs, err)
			if done {
				waiting++
			}
		}
	}
	if s.Approvals == nil {
		return 0, waiting, errors.Join(errs...)
	}
	list, err := s.Approvals.Waiting(ctx)
	errs = append(errs, err)
	var over []approval.Request
	for _, r := range list {
		if !ended(r.Tenant, r.Credential, r.GrantDigest) {
			continue
		}
		done, err := s.Approvals.End(ctx, r.ID, approval.AccessEnded)
		errs = append(errs, err)
		if done {
			r.State, r.Reason = approval.Failed, approval.AccessEnded
			over = append(over, r)
		}
	}
	// All have ended by now. A card that Telegram does not change in time keeps
	// its buttons, which do nothing.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, r := range over {
		s.closeUnanswered(ctx, r)
	}
	return len(over), waiting, errors.Join(errs...)
}

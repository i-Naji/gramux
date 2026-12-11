package app

import (
	"context"

	"github.com/i-Naji/gramux/internal/engine"
)

// States of a request to join.
const (
	JoinJoined    = "joined"
	JoinMember    = "already_member"
	JoinRequested = "requested" // sent now; an admin has to approve it
	JoinPending   = "pending"   // a request sent earlier still awaits approval
)

// JoinResult is what asking to join came to.
type JoinResult struct {
	// Source is the channel as the service names it: "@handle" or
	// "+invitehash".
	Source string `json:"source"`
	State  string `json:"state"`
}

// Join makes the account join a channel, or ask to. It looks first: an
// account that is a member, or whose request is waiting, sends nothing. That
// also makes it safe to call again when an answer was lost.
func (s *Service) Join(ctx context.Context, g Grant, account, source string) (res JoinResult, err error) {
	c, err := s.enter("join", g, account, need{scope: ScopeJoin})
	a := c.a
	defer func() {
		c.done(err, "source", named(res.Source, source), "state", res.State)
	}()
	if err != nil {
		return JoinResult{}, err
	}
	ref, err := ParseSource(source)
	if err != nil {
		return JoinResult{}, bad("source", "%q is not a channel: give @handle, a t.me link or an invite link", source)
	}
	res.Source = ref
	if !g.source(ref) {
		return res, ErrForbidden
	}
	if s.Research == nil {
		return res, ErrUnsupported
	}
	peer, err := s.Research.Resolve(ctx, a, ref)
	if err != nil {
		return res, err
	}
	m, err := s.Research.Membership(ctx, a, peer)
	if err != nil {
		return res, err
	}
	switch m {
	case engine.Member:
		res.State = JoinMember
		return res, nil
	case engine.Pending:
		res.State = JoinPending
		return res, nil
	}
	out, err := s.Research.Join(ctx, a, peer)
	if err != nil {
		return res, err
	}
	res.State = map[engine.JoinOutcome]string{
		engine.Joined: JoinJoined, engine.AlreadyMember: JoinMember, engine.Requested: JoinRequested,
	}[out]
	return res, nil
}

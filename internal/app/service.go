package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/audit"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/files"
	"github.com/i-Naji/gramux/internal/identity"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/journal"
	"github.com/i-Naji/gramux/internal/marks"
	"github.com/i-Naji/gramux/internal/policy"
)

// Service is the set of use cases behind every entry point.
type Service struct {
	Jobs *jobs.Store
	// Accounts are the Telegram accounts this instance serves.
	Accounts map[engine.Account]bool
	Light    map[engine.Account]bool
	Limits   Limits
	Now      func() time.Time
	// Wake, when set, tells the worker that a job was added.
	Wake func()
	// Login connects accounts to Telegram. It is nil when the engine has
	// no login of its own.
	Login engine.Login
	// Chats is everything done in the accounts' own chats, bots included,
	// and Actions journals what was sent or pressed. Both are nil when the
	// engine has no such surface.
	Chats   engine.Chats
	Actions *journal.Store
	// FilesDir is where downloads go and sent files come from. A file may
	// be as large as Telegram allows the account, and at most MaxFile
	// bytes when that is set.
	FilesDir string
	MaxFile  int64
	// Files knows which chat each downloaded file came from. Without it none
	// can be sent.
	Files *files.Store
	// Accesses are the grants of all accesses as configured now: what one of
	// them goes by, another does not change. Nil knows only the caller's.
	Accesses func() []policy.Grant
	// Research joins channels on request. It is nil when joining is left to
	// jobs alone.
	Research engine.Research
	// Log receives one line for every call that reads or changes a chat or
	// a membership, and the failures a caller is not shown. It may be nil.
	Log *slog.Logger
	// Observe, when set, is told of each answered tool call: the tool's
	// registered name, the code of the outcome ("ok" or a problem code), the
	// account it named if the caller has it, and how long it took.
	Observe func(tenant, account, tool, outcome string, d time.Duration)
	// ExportTime is how long one export of a chat may read; 0 means 40 s.
	ExportTime time.Duration
	// Pause waits between two looks at a chat. Tests replace it.
	Pause func(ctx context.Context, d time.Duration) error
	// AnswerGrace is how long a press waits for the bot's answer before it
	// starts watching the chat instead. Zero means two seconds.
	AnswerGrace time.Duration

	// places seals the cursors that name a chat.
	places sealer
	// doing holds the chats ShowDoing is at work in.
	doing sync.Map
	// Bots are the accounts that are bots. Their tools come in stages;
	// see botTools.
	Bots map[engine.Account]bool
	// Authority says what an access may do now. Writes that waited for
	// approval ask it just before they are carried out.
	Authority policy.Authority
	// Approvals keeps writes waiting for the owner. The bot that ApprovalBots
	// has for a tenant posts the cards of its accounts, which wait
	// ApprovalWindow.
	Approvals      *approval.Store
	ApprovalBots   map[string]engine.Account
	ApprovalWindow time.Duration
	// Caps counts writes against AccountCaps and each grant's caps. Nil
	// caps nothing.
	Caps        *caps.Store
	AccountCaps map[engine.Account]caps.Limits
	// OAuth takes the owner's answers to remote clients asking to connect.
	OAuth OAuthDecider
	// OAuthTenant is the tenant of the accesses that are offered, whose owner
	// bot asks, or "" if there are none. It may change with the accesses.
	OAuthTenant func() string
	// OAuthDoor lets new remote clients in for a time. It may be nil.
	OAuthDoor OAuthDoor
	// ApprovalsByClient says whose own MCP client may ask the person to
	// approve, where the client can; the card waits as well. Nil is nobody.
	ApprovalsByClient func(policy.Principal) bool
	// ApprovalsInSaved posts approval cards of user accounts to the
	// account's own Saved Messages, answered by a reply, instead of
	// through the approval bot.
	ApprovalsInSaved bool
	// Identities says which Telegram user an account is, and BotID what a
	// bot's token says about one that never connected, or 0. Either may be nil.
	Identities *identity.Store
	BotID      func(a engine.Account) int64
	// atWork are the approvals that a call is at, by id.
	atWork sync.Map
	// posting lets each credential post one approval card at a time.
	posting turns[string]
	// saved orders what is done in Saved Messages, where cards are answered.
	saved turns[int64]
	// statuses lets one call at a time change the status message of a key.
	statuses turns[string]
	// Marks keeps where each caller's catch-up ended.
	Marks *marks.Store
	// Jitter is the most each account waits, at random, before a message.
	Jitter map[engine.Account]time.Duration
	// OwnerBots are, by tenant, the bot accounts through which agents with
	// the owner scope, and alerts, reach the owner.
	OwnerBots map[string]engine.Account
	// BotWriter writes as bot accounts.
	BotWriter BotWriter
	// BotStore keeps what bot accounts receive; their reads come from it.
	BotStore *botstore.Store
	// Reload reads the configuration again, for ReloadAccesses. It may be nil.
	Reload func(context.Context) (Reloaded, error)
	// Work lets in what goes on beside or after a call, and ends it when the
	// service stops. Callers are let in by the entry points. It may be nil.
	Work *Work
	// Audit keeps writes and refusals. It may be nil.
	Audit *audit.Store
	// aliases holds the chats "me" and "@username" resolved to: see ResolveChat.
	aliases names
	// folders holds what "folder:Title" on grants stood for: see
	// ResolveFolders.
	folders sync.Map
}

// SourceProgress is the state of one source of a job.
type SourceProgress struct {
	Source  string `json:"source"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	Join    string `json:"join,omitempty"`
	Pages   int    `json:"history_pages"`
	Records int    `json:"records_read"`
}

// Delivery is where a job's result goes and what became of it.
type Delivery struct {
	To     string `json:"to"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	Parts  int    `json:"parts,omitempty"`
}

// Job is what a caller sees of a job.
type Job struct {
	ID              string           `json:"id"`
	Account         string           `json:"account"`
	State           string           `json:"state"`
	Reason          string           `json:"reason,omitempty"`
	Phase           string           `json:"phase,omitempty"`
	CancelRequested bool             `json:"cancel_requested,omitempty"`
	Created         time.Time        `json:"created"`
	Deadline        time.Time        `json:"deadline"`
	NextRun         time.Time        `json:"next_run"`
	Finished        *time.Time       `json:"finished,omitempty"`
	ResultReady     bool             `json:"result_ready"`
	ResearchStatus  string           `json:"research_status,omitempty"`
	Delivery        Delivery         `json:"delivery"`
	Sources         []SourceProgress `json:"sources"`
}

func (s *Service) view(ctx context.Context, j jobs.Job) (Job, error) {
	srcs, err := sourcesOf(ctx, s.Jobs.DB(), j.ID)
	if err != nil {
		return Job{}, err
	}
	return view(j, srcs)
}

// view is the public view of a job and its sources.
func view(j jobs.Job, srcs []source) (Job, error) {
	var req Request
	if err := json.Unmarshal(j.Request, &req); err != nil {
		return Job{}, err
	}
	out := Job{
		ID: j.ID, Account: j.Account, State: j.State, Reason: j.Reason, Phase: j.Phase,
		CancelRequested: j.CancelRequested, Created: j.Created, Deadline: j.Deadline, NextRun: j.NextRun,
		ResultReady: len(j.Result) > 0,
		Delivery:    Delivery{To: req.DeliverTo, State: j.Delivery, Reason: j.DeliveryReason, Parts: j.DeliveryParts},
	}
	if !j.Finished.IsZero() {
		out.Finished = &j.Finished
	}
	if out.ResultReady {
		var res struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(j.Result, &res); err != nil {
			return Job{}, err
		}
		out.ResearchStatus = res.Status
	}
	for _, src := range srcs {
		out.Sources = append(out.Sources, SourceProgress{Source: src.ref, State: src.state, Reason: src.reason, Join: src.join, Pages: src.pages, Records: src.records})
	}
	if len(srcs) == 0 {
		for _, ref := range req.Sources {
			out.Sources = append(out.Sources, SourceProgress{Source: ref, State: srcPending})
		}
	}
	return out, nil
}

// Start accepts a job and returns at once. created is false when the same
// request, or the same idempotency key, already has a job.
func (s *Service) Start(ctx context.Context, g policy.Grant, r Request) (job Job, created bool, err error) {
	defer func() {
		s.audit("research start", g, engine.Account{Tenant: g.Tenant, User: r.Account}, err,
			"source", strings.Join(r.Sources, ","), "action", job.ID)
	}()
	if _, err := lookup("research start"); err != nil {
		return Job{}, false, err
	}
	if s.Bots[engine.Account{Tenant: g.Tenant, User: r.Account}] {
		return Job{}, false, fmt.Errorf("%w: %s is a bot account; bots cannot search channels", ErrUnsupported, r.Account)
	}

	if !g.Can(policy.ScopeResearch) {
		return Job{}, false, policy.ErrForbidden
	}
	req, err := s.Limits.normalize(r)
	if err != nil {
		return Job{}, false, err
	}
	// The account comes from the grant's own list, never from anything a
	// request or a post can name freely.
	if !g.Account(req.Account) {
		return Job{}, false, policy.ErrForbidden
	}
	if !s.Accounts[engine.Account{Tenant: g.Tenant, User: req.Account}] {
		return Job{}, false, bad("account", "%s is not an account of this service", req.Account)
	}
	if req.Join && !g.Can(policy.ScopeJoin) {
		return Job{}, false, policy.ErrForbidden
	}
	if req.DeliverTo == SavedMessages && (!g.Can(policy.ScopeDeliver) || s.barsSelf(ctx, g, req.Account)) {
		return Job{}, false, policy.ErrForbidden
	}
	for _, ref := range req.Sources {
		if !g.Source(ref) {
			return Job{}, false, policy.ErrForbidden
		}
	}
	p, _ := policy.PrincipalFrom(ctx)
	if p.Credential == "" {
		return Job{}, false, policy.ErrForbidden // nobody the job could belong to
	}
	body, key, err := canonical(req)
	if err != nil {
		return Job{}, false, err
	}
	j, created, err := s.startJob(ctx, jobs.New{
		Tenant: g.Tenant, Account: req.Account, Caller: g.Name, Key: key, Request: body,
		Credential: p.Credential, GrantDigest: policy.GrantDigest(p.Grant),
		Deadline: time.Duration(req.DeadlineSeconds) * time.Second,
		// A key the service derived from the request must not pin the
		// caller to a job that ended without a result.
		Renew: strings.HasPrefix(key, "auto:"),
	})
	if err != nil {
		return Job{}, false, err
	}
	if created && s.Wake != nil {
		s.Wake()
	}
	job, err = s.view(ctx, j)
	return job, created, err
}

// barsSelf reports whether the account's own chat is blocked for sending.
// It is when nobody can tell.
func (s *Service) barsSelf(ctx context.Context, g policy.Grant, account string) bool {
	if len(g.SendBlocks) == 0 {
		return false
	}
	blocks, all := s.chatsOf(engine.Account{Tenant: g.Tenant, User: account}, g.SendBlocks)
	if !all || slices.Contains(g.SendBlocks, policy.Me) {
		return true
	}
	self, err := s.ResolveChat(ctx, g, account, policy.Me)
	return err != nil || slices.Contains(blocks, self)
}

// startJob creates a job, or returns the one under its key. Callers share a
// job while the access that started it stands. One that will not finish,
// because that access ended, is nobody's answer: it makes way for a new one.
func (s *Service) startJob(ctx context.Context, n jobs.New) (jobs.Job, bool, error) {
	old, found, err := s.Jobs.Find(ctx, n.Tenant, n.Account, n.Key)
	if err != nil {
		return jobs.Job{}, false, err
	}
	if found && (old.State == jobs.Queued || old.State == jobs.Running || old.State == jobs.Waiting || old.State == jobs.Failed && old.Reason == whyEnded(old.Credential)) {
		err := stands(ctx, s.Authority, old.Tenant, old.Credential, old.GrantDigest)
		if errors.Is(err, policy.ErrAccessEnded) {
			return s.Jobs.Replace(ctx, old, whyEnded(old.Credential), n, func(tx *sql.Tx) error { return dropDelivery(ctx, tx, old.ID) })
		}
		if err != nil {
			s.logWarn("access not checked", "job", old.ID, "err", err)
			return jobs.Job{}, false, err
		}
	}
	return s.Jobs.Create(ctx, n)
}

// find returns a job the grant may see.
func (s *Service) find(ctx context.Context, g policy.Grant, id string) (jobs.Job, error) {
	if !g.Can(policy.ScopeResearch) {
		return jobs.Job{}, policy.ErrForbidden
	}
	j, found, err := s.Jobs.Get(ctx, g.Tenant, id)
	if err != nil {
		return jobs.Job{}, err
	}
	if !found {
		return jobs.Job{}, ErrNotFound
	}
	visible, err := g.Sees(j)
	if err != nil {
		return jobs.Job{}, err
	}
	if !visible {
		return jobs.Job{}, ErrNotFound
	}
	return j, nil
}

// List returns the newest jobs the grant can see.
func (s *Service) List(ctx context.Context, g policy.Grant, limit int) ([]Job, error) {
	if !g.Can(policy.ScopeResearch) {
		return nil, policy.ErrForbidden
	}
	if limit <= 0 || limit > 50 {
		limit = 50
	}
	list, err := s.Jobs.List(ctx, g.Tenant, limit, g.Sees)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(list))
	for i, j := range list {
		ids[i] = j.ID
	}
	srcs, err := sources(ctx, s.Jobs.DB(), ids...)
	if err != nil {
		return nil, err
	}
	out := make([]Job, len(list))
	for i, j := range list {
		if out[i], err = view(j, srcs[j.ID]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Status reports a job and the progress of each of its sources.
func (s *Service) Status(ctx context.Context, g policy.Grant, id string) (Job, error) {
	j, err := s.find(ctx, g, id)
	if err != nil {
		return Job{}, err
	}
	return s.view(ctx, j)
}

// Cancel asks a job to stop. Work stops before its next step. Joins already
// made and messages already delivered are not undone.
func (s *Service) Cancel(ctx context.Context, g policy.Grant, id string) (job Job, err error) {
	defer func() {
		account := job.Account
		if account == "" && len(g.Accounts) == 1 {
			account = g.Accounts[0]
		}
		s.audit("research cancel", g, engine.Account{Tenant: g.Tenant, User: account}, err, "action", id)
	}()
	if _, err := lookup("research cancel"); err != nil {
		return Job{}, err
	}
	if _, err := s.find(ctx, g, id); err != nil {
		return Job{}, err
	}
	j, found, err := s.Jobs.RequestCancel(ctx, g.Tenant, id)
	if err != nil {
		return Job{}, err
	}
	if !found {
		return Job{}, ErrNotFound
	}
	return s.view(ctx, j)
}

// Result returns the stored result of a job. A caller without the evidence
// scope gets it without the text of the posts.
func (s *Service) Result(ctx context.Context, g policy.Grant, id string) (*Result, error) {
	j, err := s.find(ctx, g, id)
	if err != nil {
		return nil, err
	}
	if len(j.Result) == 0 {
		return nil, ErrNotReady
	}
	var res Result
	if err := json.Unmarshal(j.Result, &res); err != nil {
		return nil, err
	}
	if !g.Can(policy.ScopeEvidence) {
		for i := range res.Findings {
			res.Findings[i].Excerpt, res.Findings[i].Author = "", ""
		}
	}
	return &res, nil
}

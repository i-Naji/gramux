package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/outbox"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// Phases of a job, stored in the job row. Each step moves a job forward by
// one engine call or one decision and commits it, so a restart resumes at
// the step that was interrupted.
const (
	phaseOpen    = "open"    // resolve each source and settle membership
	phaseRead    = "read"    // search and page history
	phaseReport  = "report"  // choose findings, ask for their links, store the result
	phaseDeliver = "deliver" // send the stored parts
)

// Source states while a job runs. The final ones are the coverage statuses.
const (
	srcPending = "pending" // not opened yet
	srcOpen    = "open"    // may be read
)

// needsJoin is the state and the reason of a source that the account is not in,
// when the owner wants to be asked before it joins.
const needsJoin = "needs_join"

// Delivery states of a job, beyond the outbox's own.
const (
	DeliveryNone    = "none"    // the job was asked to send nothing
	DeliveryPending = "pending" // parts are stored and not all settled
	DeliveryFailed  = "failed"  // given up; the result is still readable
	// DeliveryPartly: the job was stopped after some parts had arrived.
	DeliveryPartly = "partly_sent"
)

// Worker runs research jobs. It implements jobs.Handler.
type Worker struct {
	Research engine.Research
	// Authority says whether a job's access still stands. Without one, none
	// does.
	Authority policy.Authority
	Outbox    *outbox.Outbox
	Limits    Limits
	Now       func() time.Time
	// Work lets in what changes something at Telegram, which goes on for some
	// time when the service stops. It may be nil.
	Work *Work
}

var _ jobs.Handler = (*Worker)(nil)

type source struct {
	idx                      int
	ref, peer, state, reason string
	join, cursor             string
	pages, records           int
	searched                 bool
	termsDone                int // search terms read so far
}

// sourcesOf reads the sources of one job, in order.
func sourcesOf(ctx context.Context, db *sqlite.DB, jobID string) ([]source, error) {
	all, err := sources(ctx, db, jobID)
	return all[jobID], err
}

// sources reads the sources of jobs, each job's in order.
func sources(ctx context.Context, db *sqlite.DB, jobIDs ...string) (map[string][]source, error) {
	ids, err := json.Marshal(jobIDs)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT job_id, idx, ref, peer, state, reason, join_state, cursor, pages, records, searched, terms_done
		FROM job_source WHERE job_id IN (SELECT value FROM json_each(?)) ORDER BY job_id, idx`, string(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]source, len(jobIDs))
	for rows.Next() {
		var id string
		var s source
		if err := rows.Scan(&id, &s.idx, &s.ref, &s.peer, &s.state, &s.reason, &s.join, &s.cursor, &s.pages, &s.records, &s.searched, &s.termsDone); err != nil {
			return nil, err
		}
		out[id] = append(out[id], s)
	}
	return out, rows.Err()
}

func saveSource(ctx context.Context, tx *sql.Tx, jobID string, s source) error {
	_, err := tx.ExecContext(ctx, `UPDATE job_source SET peer = ?, state = ?, reason = ?, join_state = ?, cursor = ?,
		pages = ?, searched = ?, terms_done = ?, records = (SELECT count(*) FROM job_record WHERE job_id = ? AND peer = ?)
		WHERE job_id = ? AND idx = ?`, s.peer, s.state, s.reason, s.join, s.cursor, s.pages, s.searched, s.termsDone,
		jobID, s.peer, jobID, s.idx)
	return err
}

func saveRecords(ctx context.Context, tx *sql.Tx, jobID string, msgs []engine.Message) error {
	for _, m := range msgs {
		var fwdPeer string
		var fwdID int
		if m.Forward != nil {
			fwdPeer, fwdID = m.Forward.Peer, m.Forward.ID
		}
		var edited int64
		if !m.Edited.IsZero() {
			edited = m.Edited.Unix()
		}
		// A record read twice keeps its newest version and any link
		// already asked for.
		if _, err := tx.ExecContext(ctx, `INSERT INTO job_record (job_id, peer, msg_id, date, edited, text, author, public, fwd_peer, fwd_id, reply_to)
			VALUES (?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT (job_id, peer, msg_id) DO UPDATE SET date = excluded.date, edited = excluded.edited, text = excluded.text,
				author = excluded.author, public = excluded.public, fwd_peer = excluded.fwd_peer, fwd_id = excluded.fwd_id,
				reply_to = excluded.reply_to
			WHERE excluded.edited >= job_record.edited`,
			jobID, m.Ref.Peer, m.Ref.ID, m.Date.Unix(), edited, m.Text, m.Author, m.Public, fwdPeer, fwdID, m.ReplyTo); err != nil {
			return err
		}
	}
	return nil
}

func setPhase(ctx context.Context, tx *sql.Tx, jobID, phase string) error {
	_, err := tx.ExecContext(ctx, `UPDATE job SET phase = ? WHERE id = ?`, phase, jobID)
	return err
}

// pause turns an engine error that means "not now" into a wait. During
// research the wait never runs past the deadline, where the job reports
// what it has.
func (w *Worker) pause(c *jobs.Claim, err error, capAtDeadline bool) (jobs.Outcome, bool) {
	var flood engine.FloodWait
	var until time.Time
	var reason string
	switch {
	case errors.As(err, &flood):
		until, reason = w.Now().Add(flood.Wait), "flood_wait"
	case errors.Is(err, engine.ErrNotAuthorized):
		until, reason = w.Now().Add(w.Limits.AccountRetry), "account_not_connected"
	default:
		return jobs.Outcome{}, false
	}
	if capAtDeadline && until.After(c.Job.Deadline) {
		until = c.Job.Deadline
	}
	return jobs.WaitUntil(until, reason), true
}

// allowed checks that the access that started a job still stands. It is asked
// at the start of each step, and again directly before one joins or sends.
func (w *Worker) allowed(ctx context.Context, j jobs.Job) error {
	return stands(ctx, w.Authority, j.Tenant, j.Credential, j.GrantDigest)
}

// What a job does at Telegram, by the names in operations.
const (
	effectJoin    = "research join"
	effectDeliver = "research deliver"
)

// effects are all of them.
var effects = []string{effectJoin, effectDeliver}

// effect checks a job's access directly before one of its effects, and returns
// what it allows now. An effect that is not in operations does nothing.
func (w *Worker) effect(ctx context.Context, j jobs.Job, what string) (policy.Grant, error) {
	op, err := lookup(what)
	if err != nil {
		return policy.Grant{}, err
	}
	g, err := standing(ctx, w.Authority, j.Tenant, j.Credential, j.GrantDigest)
	if err != nil {
		return policy.Grant{}, err
	}
	if !op.write() || !g.Can(op.Scope) || !g.Account(j.Account) {
		return policy.Grant{}, policy.ErrAccessEnded
	}
	return g, nil
}

// Step does the next piece of work of a held job. A job whose access ended
// stops for good.
func (w *Worker) Step(ctx context.Context, c *jobs.Claim) (jobs.Outcome, error) {
	err := w.allowed(ctx, c.Job)
	var out jobs.Outcome
	if err == nil {
		out, err = w.step(ctx, c)
	}
	if errors.Is(err, policy.ErrAccessEnded) {
		return jobs.Finished(jobs.Failed, whyEnded(c.Job.Credential)), c.Tx(ctx, func(tx *sql.Tx) error { return dropDelivery(ctx, tx, c.Job.ID) })
	}
	return out, err
}

// dropDelivery settles the delivery of a job that stops. The reason counts the
// parts that arrived; one whose answer was lost may have arrived too.
func dropDelivery(ctx context.Context, tx *sql.Tx, jobID string) error {
	var parts, sent, doubt int
	if err := tx.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE o.state IN (?, ?)), count(*) FILTER (WHERE o.state = 'reserved' AND o.in_doubt_since <> 0 OR o.state = ?)
		FROM job j JOIN outbox o ON o.tenant = j.tenant AND o.account = j.account AND o.key LIKE 'job/' || j.id || '/%'
		WHERE j.id = ? AND j.delivery = ?`, outbox.Sent, outbox.AppliedNoReceipt, outbox.Uncertain, jobID, DeliveryPending).Scan(&parts, &sent, &doubt); err != nil || parts == 0 {
		return err
	}
	state, reason := DeliveryFailed, "access_ended"
	if sent > 0 {
		state, reason = DeliveryPartly, fmt.Sprintf("access_ended: %d of %d parts were sent", sent, parts)
	}
	switch {
	case doubt > 0:
		state = outbox.Uncertain
	case sent == parts:
		state, reason = outbox.Sent, "" // the access ended after the last one
	}
	_, err := tx.ExecContext(ctx, `UPDATE job SET delivery = ?, delivery_reason = ? WHERE id = ?`, state, reason, jobID)
	return err
}

func (w *Worker) step(ctx context.Context, c *jobs.Claim) (jobs.Outcome, error) {
	var req Request
	if err := json.Unmarshal(c.Job.Request, &req); err != nil {
		return jobs.Finished(jobs.Failed, "stored request is unreadable"), nil
	}
	a := engine.Account{Tenant: c.Job.Tenant, User: c.Job.Account}
	switch c.Job.Phase {
	case "":
		return jobs.Again(), c.Tx(ctx, func(tx *sql.Tx) error {
			for i, ref := range req.Sources {
				if _, err := tx.ExecContext(ctx, `INSERT INTO job_source (job_id, idx, ref, state) VALUES (?,?,?,?)
					ON CONFLICT (job_id, idx) DO NOTHING`, c.Job.ID, i, ref, srcPending); err != nil {
					return err
				}
			}
			return setPhase(ctx, tx, c.Job.ID, phaseOpen)
		})
	case phaseOpen, phaseRead:
		if !w.Now().Before(c.Job.Deadline) {
			return jobs.Again(), w.expire(ctx, c)
		}
		srcs, err := sourcesOf(ctx, c.Store().DB(), c.Job.ID)
		if err != nil {
			return jobs.Outcome{}, err
		}
		if c.Job.Phase == phaseOpen {
			return w.open(ctx, c, a, req, srcs)
		}
		return w.read(ctx, c, a, req, srcs)
	case phaseReport:
		return w.report(ctx, c, a, req)
	case phaseDeliver:
		return w.deliver(ctx, c, a)
	}
	return jobs.Finished(jobs.Failed, "unknown phase "+c.Job.Phase), nil
}

// expire ends research at the deadline. A source that was being read is
// partial; one that was never opened is missing.
func (w *Worker) expire(ctx context.Context, c *jobs.Claim) error {
	return c.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE job_source SET reason = 'deadline',
			state = CASE WHEN state = ? AND (pages > 0 OR searched = 1 OR terms_done > 0) THEN ? ELSE ? END
			WHERE job_id = ? AND state IN (?, ?)`, srcOpen, Partial, Missing, c.Job.ID, srcPending, srcOpen); err != nil {
			return err
		}
		return setPhase(ctx, tx, c.Job.ID, phaseReport)
	})
}

// open resolves the next source and settles membership. Every source is
// opened before any is read, so a forward can be traced to its origin
// whatever order the owner listed the sources in.
func (w *Worker) open(ctx context.Context, c *jobs.Claim, a engine.Account, req Request, srcs []source) (jobs.Outcome, error) {
	for _, s := range srcs {
		if s.state != srcPending {
			continue
		}
		if err := w.openOne(ctx, c, a, req, &s); err != nil {
			if out, ok := w.pause(c, err, true); ok {
				return out, nil
			}
			return jobs.Outcome{}, err
		}
		ctx := context.WithoutCancel(ctx) // it may have joined just before the stop
		return jobs.Again(), c.Tx(ctx, func(tx *sql.Tx) error { return saveSource(ctx, tx, c.Job.ID, s) })
	}
	return jobs.Again(), c.Tx(ctx, func(tx *sql.Tx) error { return setPhase(ctx, tx, c.Job.ID, phaseRead) })
}

func (w *Worker) openOne(ctx context.Context, c *jobs.Claim, a engine.Account, req Request, s *source) error {
	miss := func(reason, join string) error {
		s.state, s.reason, s.join = Missing, reason, join
		return nil
	}
	peer, err := w.Research.Resolve(ctx, a, s.ref)
	switch {
	case errors.Is(err, engine.ErrNotFound):
		return miss("not_found", "")
	case errors.Is(err, engine.ErrDenied):
		return miss("denied", "")
	case err != nil:
		return err
	}
	s.peer = peer
	m, err := w.Research.Membership(ctx, a, peer)
	if err != nil {
		return err
	}
	switch m {
	case engine.Member:
		s.state, s.join = srcOpen, "already_member"
	case engine.Pending:
		// A request is already out. Another would be a second change on
		// Telegram that tells us nothing new.
		return miss("approval_pending", "pending")
	case engine.JoinUnknown:
		// One may be out. Only a person can find out, or ask again.
		return miss("join_uncertain", "uncertain")
	case engine.NotMember:
		if !req.Join {
			// A public channel can be read without joining. Whether this
			// one can shows on the first read.
			s.state, s.join = srcOpen, "not_joined"
			return nil
		}
		g, err := w.effect(ctx, c.Job, effectJoin)
		if err != nil {
			return err
		}
		if slices.Contains(g.Approve, policy.ClassJoin) {
			// A job cannot wait for the owner. What can be read without joining
			// is read, and the rest is said to need it.
			s.state, s.join = srcOpen, needsJoin
			return nil
		}
		ctx, end, err := w.Work.Write(ctx)
		if err != nil {
			return err
		}
		defer end()
		if err := c.Held(ctx); err != nil {
			return err // the job is no longer ours: nothing is joined
		}
		out, err := w.Research.Join(ctx, a, peer)
		switch {
		case errors.Is(err, engine.ErrDenied):
			return miss("denied", "denied")
		case err != nil && !notApplied(err) && ctx.Err() == nil:
			return miss("join_uncertain", "uncertain")
		case errors.Is(err, engine.ErrNotFound), errors.Is(err, engine.ErrRejected):
			return miss("denied", "refused")
		case err != nil:
			return err
		case out == engine.Requested:
			return miss("approval_pending", "requested")
		case out == engine.Unanswered:
			return miss("join_uncertain", "uncertain")
		}
		s.state, s.join = srcOpen, "joined"
	}
	return nil
}

// read does one search or one history page of the next open source.
func (w *Worker) read(ctx context.Context, c *jobs.Claim, a engine.Account, req Request, srcs []source) (jobs.Outcome, error) {
	for _, s := range srcs {
		if s.state != srcOpen {
			continue
		}
		msgs, err := w.readOne(ctx, a, req, &s)
		switch {
		case errors.Is(err, engine.ErrDenied):
			s.state, s.reason = Missing, "denied"
			switch s.join {
			case "not_joined":
				s.reason = "not_a_member"
			case needsJoin:
				s.reason = needsJoin
			}
			if s.searched || s.termsDone > 0 || s.pages > 0 {
				// What was read before access ended still counts.
				s.state = Partial
			}
		case err != nil:
			if out, ok := w.pause(c, err, true); ok {
				return out, nil
			}
			return jobs.Outcome{}, err
		}
		return jobs.Again(), c.Tx(ctx, func(tx *sql.Tx) error {
			if err := saveRecords(ctx, tx, c.Job.ID, msgs); err != nil {
				return err
			}
			return saveSource(ctx, tx, c.Job.ID, s)
		})
	}
	return jobs.Again(), c.Tx(ctx, func(tx *sql.Tx) error { return setPhase(ctx, tx, c.Job.ID, phaseReport) })
}

func (w *Worker) readOne(ctx context.Context, a engine.Account, req Request, s *source) ([]engine.Message, error) {
	if !s.searched && s.termsDone < len(req.Terms) {
		// One term a call, saved with its results: a pause on a later term
		// does not read the earlier ones again.
		found, err := w.Research.Search(ctx, a, s.peer, req.Terms[s.termsDone])
		if err != nil {
			return nil, err
		}
		s.termsDone++
		s.searched = s.termsDone >= len(req.Terms)
		return found, nil
	}
	// Search is a shortcut, not coverage. Only a record older than the
	// window, or the end of the channel, proves the window was read.
	page, err := w.Research.History(ctx, a, s.peer, engine.Cursor(s.cursor))
	if err != nil {
		return nil, err
	}
	s.pages++
	closed := page.End
	for _, m := range page.Messages {
		if m.Date.Before(req.Start) {
			closed = true
		}
	}
	switch {
	case closed:
		s.state = Complete
	case string(page.Next) == s.cursor:
		s.state, s.reason = Partial, "stalled_cursor"
	case s.pages >= req.MaxPagesPerSource:
		s.state, s.reason = Partial, "page_cap"
	}
	s.cursor = string(page.Next)
	return page.Messages, nil
}

func records(ctx context.Context, db *sqlite.DB, jobID string, srcs []source) ([]record, error) {
	byPeer := map[string]string{}
	for _, s := range srcs {
		if s.peer != "" {
			byPeer[s.peer] = s.ref
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT peer, msg_id, date, edited, text, author, public, fwd_peer, fwd_id, reply_to, link, linked
		FROM job_record WHERE job_id = ?`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []record
	for rows.Next() {
		var (
			r            record
			date, edited int64
			fwdPeer      string
			fwdID        int
		)
		m := &r.msg
		if err := rows.Scan(&m.Ref.Peer, &m.Ref.ID, &date, &edited, &m.Text, &m.Author, &m.Public, &fwdPeer, &fwdID,
			&m.ReplyTo, &r.link, &r.linked); err != nil {
			return nil, err
		}
		m.Date = time.Unix(date, 0).UTC()
		if edited != 0 {
			m.Edited = time.Unix(edited, 0).UTC()
		}
		if fwdPeer != "" {
			m.Forward = &engine.MsgRef{Peer: fwdPeer, ID: fwdID}
		}
		r.source = byPeer[m.Ref.Peer]
		out = append(out, r)
	}
	return out, rows.Err()
}

// ownNames gives each channel one name among the records of a job: the first of
// the job's own sources that names it. Two sources can be one channel, and the
// engine tells where a forward came from by the name of its record, which can be
// the private link of someone else.
func (w *Worker) ownNames(ctx context.Context, a engine.Account, srcs []source, recs []record) error {
	own := map[string]source{} // by the name of the record
	same := map[string]string{}
	record := func(peer string) (string, error) {
		if name, ok := same[peer]; ok {
			return name, nil
		}
		name, err := w.Research.Record(ctx, a, peer)
		if errors.Is(err, engine.ErrNotFound) {
			name, err = peer, nil
		}
		if err == nil {
			same[peer] = name
		}
		return name, err
	}
	for _, s := range srcs {
		if s.peer == "" {
			continue
		}
		name, err := record(s.peer)
		if err != nil {
			return err
		}
		if _, ok := own[name]; !ok {
			own[name] = s
		}
	}
	for i := range recs {
		r := &recs[i]
		name, err := record(r.msg.Ref.Peer)
		if err != nil {
			return err
		}
		if s, ok := own[name]; ok {
			r.msg.Ref.Peer, r.source = s.peer, s.ref
		}
		if f := r.msg.Forward; f != nil {
			if name, err = record(f.Peer); err != nil {
				return err
			}
			if s, ok := own[name]; ok {
				r.msg.Forward = &engine.MsgRef{Peer: s.peer, ID: f.ID}
			}
		}
	}
	return nil
}

func partKey(jobID string, n int) string { return fmt.Sprintf("job/%s/%d", jobID, n) }

// report chooses the findings, asks the engine for the link of each one,
// and stores the result together with its delivery parts.
func (w *Worker) report(ctx context.Context, c *jobs.Claim, a engine.Account, req Request) (jobs.Outcome, error) {
	srcs, err := sourcesOf(ctx, c.Store().DB(), c.Job.ID)
	if err != nil {
		return jobs.Outcome{}, err
	}
	recs, err := records(ctx, c.Store().DB(), c.Job.ID, srcs)
	if err != nil {
		return jobs.Outcome{}, err
	}
	if err := w.ownNames(ctx, a, srcs, recs); err != nil {
		if out, ok := w.pause(c, err, true); ok {
			return out, nil
		}
		return jobs.Outcome{}, err
	}
	linked := map[string]record{}
	for _, r := range recs {
		linked[r.msg.Ref.String()] = r
	}
	found, dropped := findings(req, recs, w.Limits)
	late := !w.Now().Before(c.Job.Deadline)
	for i := range found {
		f := &found[i]
		if linked[f.Ref].linked {
			continue
		}
		// One request per cited post, and only for posts that are cited.
		link, err := w.Research.Link(ctx, a, engine.MsgRef{Peer: f.Peer, ID: f.MessageID})
		switch {
		case err == nil:
		case errors.Is(err, engine.ErrDenied), errors.Is(err, engine.ErrNotFound), late:
			// No link is better than an invented one, and past the
			// deadline the result is not held back for links.
			link = ""
		default:
			if out, ok := w.pause(c, err, true); ok {
				return out, nil
			}
			return jobs.Outcome{}, err
		}
		f.Link = link
		if err := c.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE job_record SET link = ?, linked = 1 WHERE job_id = ? AND peer = ? AND msg_id = ?`,
				link, c.Job.ID, f.Peer, f.MessageID)
			return err
		}); err != nil {
			return jobs.Outcome{}, err
		}
	}

	res := Result{
		Version: 1, JobID: c.Job.ID, Question: req.Question, Terms: req.Terms, Start: req.Start, End: req.End,
		Findings: found, Dropped: dropped, GeneratedAt: w.Now().UTC(),
	}
	if res.Findings == nil {
		res.Findings = []Finding{}
	}
	for _, s := range srcs {
		res.Coverage = append(res.Coverage, Coverage{Source: s.ref, Status: s.state, Reason: s.reason, Join: s.join, Pages: s.pages, Records: s.records})
	}
	res.Status = overall(res.Coverage)
	body, err := json.Marshal(res)
	if err != nil {
		return jobs.Outcome{}, err
	}
	var parts []string
	delivery := DeliveryNone
	if req.DeliverTo == SavedMessages {
		parts, delivery = Render(&res, w.Limits.PartUnits), DeliveryPending
	}
	// The result and its delivery are stored together: there is never a
	// result whose delivery was forgotten, nor a delivery of a result that
	// was not kept.
	return jobs.Again(), c.Tx(ctx, func(tx *sql.Tx) error {
		for i, text := range parts {
			if err := w.Outbox.Enqueue(ctx, tx, a, partKey(c.Job.ID, i+1), text); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE job SET result = ?, phase = ?, delivery = ?, delivery_parts = ? WHERE id = ?`,
			string(body), phaseDeliver, delivery, len(parts), c.Job.ID); err != nil {
			return err
		}
		// The posts that were read are not kept once the result exists.
		_, err := tx.ExecContext(ctx, `DELETE FROM job_record WHERE job_id = ?`, c.Job.ID)
		return err
	})
}

// deliver sends the next unsettled part, or settles the job when none is
// left.
func (w *Worker) deliver(ctx context.Context, c *jobs.Claim, a engine.Account) (jobs.Outcome, error) {
	settle := func(state, reason string) (jobs.Outcome, error) {
		return jobs.Finished(jobs.Done, ""), c.Tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE job SET delivery = ?, delivery_reason = ? WHERE id = ?`, state, reason, c.Job.ID)
			return err
		})
	}
	if c.Job.Delivery != DeliveryPending {
		return jobs.Finished(jobs.Done, ""), nil
	}
	final := outbox.Sent
	for n := 1; n <= c.Job.DeliveryParts; n++ {
		key := partKey(c.Job.ID, n)
		out, found, err := w.Outbox.State(ctx, a, key)
		if err != nil {
			return jobs.Outcome{}, err
		}
		if !found {
			return jobs.Outcome{}, fmt.Errorf("delivery part %d of job %s is not stored", n, c.Job.ID)
		}
		if out.State == outbox.Reserved {
			if _, err := w.effect(ctx, c.Job, effectDeliver); err != nil {
				return jobs.Outcome{}, err
			}
			var end func()
			if ctx, end, err = w.Work.Write(ctx); err != nil {
				return jobs.Outcome{}, err
			}
			defer end() // not before it is on record
			if err := c.Held(ctx); err != nil {
				return jobs.Outcome{}, err // the job is no longer ours: nothing is sent
			}
			if out, err = w.Outbox.Deliver(ctx, w.Research, a, key, ""); err != nil {
				return jobs.Outcome{}, err
			}
			if (out.State == outbox.Sent || out.State == outbox.AppliedNoReceipt) && n < c.Job.DeliveryParts {
				// One send per step: the lease is renewed and a cancel
				// is seen before the next part goes out.
				return jobs.Again(), c.Tx(ctx, func(*sql.Tx) error { return nil })
			}
		}
		switch out.State {
		case outbox.Sent:
		case outbox.AppliedNoReceipt:
			if final == outbox.Sent {
				final = outbox.AppliedNoReceipt
			}
		case outbox.Retryable:
			// Telegram answered and did not apply the send.
			tries := c.Job.DeliveryTries + 1
			if tries >= w.Limits.DeliveryTries {
				return settle(DeliveryFailed, out.Reason)
			}
			pause := max(out.Wait, w.Limits.DeliveryRetry)
			return jobs.WaitUntil(w.Now().Add(pause), "delivery_retry"), c.Tx(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE job SET delivery_tries = ? WHERE id = ?`, tries, c.Job.ID)
				return err
			})
		case outbox.Uncertain:
			if out.Reason == "no_reply" {
				// The same identifier is tried again inside the outbox's
				// window, which settles whether the message exists.
				return jobs.WaitUntil(w.Now().Add(w.Limits.DoubtRetry), "delivery_in_doubt"), nil
			}
			final = outbox.Uncertain
		}
	}
	return settle(final, "")
}

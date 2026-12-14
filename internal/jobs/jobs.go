// Package jobs is the durable queue. A job is created once per idempotency
// key, claimed under a lease, and every write its holder makes is fenced: a
// holder whose lease was taken over cannot commit. What a job does while it
// is held belongs to the handler in package app.
package jobs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// States.
const (
	Queued    = "queued"
	Running   = "running"
	Waiting   = "waiting" // released until NextRun; Reason says why
	Done      = "done"
	Cancelled = "cancelled"
	Failed    = "failed"
)

var (
	// ErrKeyReused means the idempotency key already names a job that was
	// created from a different request.
	ErrKeyReused = errors.New("jobs: idempotency key reused for a different request")
	// ErrLostLease means another worker has taken the job over. Nothing the
	// old holder tried to write was committed.
	ErrLostLease = errors.New("jobs: lease lost")
)

// New is a job to create.
type New struct {
	Tenant, Account string
	Caller          string // the name of the access that asked
	// Credential is who asked, and GrantDigest what it was allowed then; the
	// handler compares both before it acts.
	Credential, GrantDigest string
	Key                     string // idempotency key, unique per account
	Request                 []byte // canonical request, opaque here
	Deadline                time.Duration
	// Renew lets this request replace a job under the same key that was
	// cancelled or failed. A job that is running or done is still returned.
	Renew bool
}

// Job is a stored job. Phase, Result and the delivery fields are written by
// the handler.
type Job struct {
	ID, Tenant, Account, Caller, Key string
	Request                          []byte
	State, Reason, Phase             string
	CancelRequested                  bool
	Created, Deadline, NextRun       time.Time
	Finished                         time.Time
	Failures                         int
	Result                           []byte
	Delivery, DeliveryReason         string
	DeliveryParts, DeliveryTries     int
	Credential, GrantDigest          string // both empty in a job from before they were kept
}

// Store keeps jobs in the service database.
type Store struct {
	db  *sqlite.DB
	now func() time.Time
}

// NewStore builds a store over the service database.
func NewStore(db *sqlite.DB, now func() time.Time) *Store { return &Store{db: db, now: now} }

// DB returns the database, for handlers that keep their own tables in it.
func (s *Store) DB() *sqlite.DB { return s.db }

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

const cols = `id, tenant, account, caller, idem_key, request, state, reason, phase, cancel_requested,
	created_at, deadline_at, next_run_at, finished_at, failures, result, delivery, delivery_reason,
	delivery_parts, delivery_tries, credential, grant_digest`

func scan(row interface{ Scan(...any) error }) (Job, error) {
	var (
		j                                 Job
		request, result                   string
		created, deadline, next, finished int64
	)
	err := row.Scan(&j.ID, &j.Tenant, &j.Account, &j.Caller, &j.Key, &request, &j.State, &j.Reason, &j.Phase,
		&j.CancelRequested, &created, &deadline, &next, &finished, &j.Failures, &result, &j.Delivery,
		&j.DeliveryReason, &j.DeliveryParts, &j.DeliveryTries, &j.Credential, &j.GrantDigest)
	if err != nil {
		return j, err
	}
	j.Request, j.Result = []byte(request), []byte(result)
	j.Created, j.Deadline, j.NextRun = time.Unix(created, 0).UTC(), time.Unix(deadline, 0).UTC(), time.Unix(next, 0).UTC()
	if finished != 0 {
		j.Finished = time.Unix(finished, 0).UTC()
	}
	return j, nil
}

// Create stores a job, or returns the one already stored under the same key
// of the same account. created reports which.
func (s *Store) Create(ctx context.Context, n New) (job Job, created bool, err error) {
	id, err := newID()
	if err != nil {
		return Job{}, false, err
	}
	sum := sha256.Sum256(n.Request)
	hash := hex.EncodeToString(sum[:])
	now := s.now().Unix()
	if n.Renew {
		// The ended job keeps its row under a key nothing else can ask for.
		if _, err := s.db.ExecContext(ctx, `UPDATE job SET idem_key = idem_key || '#' || id
			WHERE tenant = ? AND account = ? AND idem_key = ? AND state IN (?, ?)`,
			n.Tenant, n.Account, n.Key, Cancelled, Failed); err != nil {
			return Job{}, false, err
		}
	}
	return insert(ctx, s.db, n, id, hash, now)
}

// insert stores a job unless its key is taken, and returns the one under the
// key.
func insert(ctx context.Context, db interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, n New, id, hash string, now int64) (job Job, created bool, err error) {
	res, err := db.ExecContext(ctx, `INSERT INTO job (id, tenant, account, caller, idem_key, request_hash, request,
		state, created_at, deadline_at, next_run_at, credential, grant_digest) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT (tenant, account, idem_key) DO NOTHING`,
		id, n.Tenant, n.Account, n.Caller, n.Key, hash, string(n.Request), Queued, now,
		now+int64(n.Deadline/time.Second), now, n.Credential, n.GrantDigest)
	if err != nil {
		return Job{}, false, err
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return Job{}, false, err
	}
	var stored string
	row := db.QueryRowContext(ctx, `SELECT request_hash, `+cols+` FROM job WHERE tenant = ? AND account = ? AND idem_key = ?`,
		n.Tenant, n.Account, n.Key)
	job, err = scan(prefixed{row, &stored})
	if err != nil {
		return Job{}, false, err
	}
	if stored != hash {
		return Job{}, false, ErrKeyReused
	}
	return job, inserted == 1, nil
}

// Find returns the job under a key of an account.
func (s *Store) Find(ctx context.Context, tenant, account, key string) (Job, bool, error) {
	j, err := scan(s.db.QueryRowContext(ctx, `SELECT `+cols+` FROM job WHERE tenant = ? AND account = ? AND idem_key = ?`, tenant, account, key))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	return j, err == nil, err
}

// Replace ends a job that is not done as Failed, for a reason, and creates
// another one under its key, in one transaction. The ended job keeps its row;
// a worker that holds it loses it. Of two callers that replace one job, the
// second gets the first one's. settle does what else ending the job takes.
func (s *Store) Replace(ctx context.Context, old Job, reason string, n New, settle func(tx *sql.Tx) error) (job Job, created bool, err error) {
	id, err := newID()
	if err != nil {
		return Job{}, false, err
	}
	sum := sha256.Sum256(n.Request)
	now := s.now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE job SET idem_key = idem_key || '#' || id, state = ?, reason = ?,
			finished_at = CASE WHEN finished_at = 0 THEN ? ELSE finished_at END, lease_owner = '', lease_until = 0
		WHERE id = ? AND idem_key = ? AND state <> ? AND state <> ?`, Failed, reason, now, old.ID, n.Key, Done, Cancelled)
	if err != nil {
		return Job{}, false, err
	}
	if ended, err := res.RowsAffected(); err != nil {
		return Job{}, false, err
	} else if ended == 1 {
		if err := settle(tx); err != nil {
			return Job{}, false, err
		}
	}
	if job, created, err = insert(ctx, tx, n, id, hex.EncodeToString(sum[:]), now); err != nil {
		return Job{}, false, err
	}
	return job, created, tx.Commit()
}

// prefixed scans one leading column before the job columns.
type prefixed struct {
	row   *sql.Row
	first any
}

func (p prefixed) Scan(dest ...any) error { return p.row.Scan(append([]any{p.first}, dest...)...) }

// Get returns a job of the tenant. A job of another tenant is not found.
func (s *Store) Get(ctx context.Context, tenant, id string) (Job, bool, error) {
	j, err := scan(s.db.QueryRowContext(ctx, `SELECT `+cols+` FROM job WHERE tenant = ? AND id = ?`, tenant, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	return j, err == nil, err
}

// briefCols are cols with no more of the result than its status.
var briefCols = strings.Replace(cols, " result,", ` CASE WHEN result = '' THEN '' ELSE json_object('status', json_extract(result, '$.status')) END,`, 1)

// List returns up to limit of a tenant's jobs that keep accepts, newest
// first. Of a job's result it has only the status.
func (s *Store) List(ctx context.Context, tenant string, limit int, keep func(Job) (bool, error)) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+briefCols+` FROM job WHERE tenant = ? ORDER BY created_at DESC, rowid DESC`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for len(out) < limit && rows.Next() {
		j, err := scan(rows)
		if err != nil {
			return nil, err
		}
		ok, err := keep(j)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, j)
		}
	}
	return out, rows.Err()
}

// RequestCancel stops a job nobody holds at once and flags a held one for
// its holder. A finished job is returned unchanged.
func (s *Store) RequestCancel(ctx context.Context, tenant, id string) (Job, bool, error) {
	// One statement: the holder may release the job at any moment, and a
	// cancel must land on whichever state the job is in.
	if _, err := s.db.ExecContext(ctx, `UPDATE job SET cancel_requested = 1,
			state = CASE WHEN state = ? THEN state ELSE ? END,
			reason = CASE WHEN state = ? THEN reason ELSE 'cancelled' END,
			finished_at = CASE WHEN state = ? THEN finished_at ELSE ? END
		WHERE tenant = ? AND id = ? AND state IN (?, ?, ?)`,
		Running, Cancelled, Running, Running, s.now().Unix(), tenant, id, Queued, Waiting, Running); err != nil {
		return Job{}, false, err
	}
	return s.Get(ctx, tenant, id)
}

// Unfinished returns the jobs of all tenants that have not ended, without
// their results.
func (s *Store) Unfinished(ctx context.Context) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+briefCols+` FROM job WHERE state IN (?, ?, ?)`, Queued, Waiting, Running)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// Stop ends a job that nobody holds, with what also does in the same
// transaction. It reports whether this call did.
func (s *Store) Stop(ctx context.Context, id, state, reason string, also func(tx *sql.Tx) error) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE job SET state = ?, reason = ?, finished_at = ? WHERE id = ? AND state IN (?, ?)`,
		state, reason, s.now().Unix(), id, Queued, Waiting)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if err := also(tx); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// Claim is a held job. Its methods fail with ErrLostLease once another
// worker has taken the job over.
type Claim struct {
	Job   Job
	s     *Store
	fence int64
	lease time.Duration
}

// Claim takes the next runnable job: one that is queued or whose wait is
// over, or a running one whose lease expired. An account runs one job at a
// time, so a job is skipped while another job of its account is held. It
// returns nil when nothing is runnable.
func (s *Store) Claim(ctx context.Context, owner string, lease time.Duration) (*Claim, error) {
	now := s.now().Unix()
	var fence int64
	row := s.db.WriteRowContext(ctx, `UPDATE job SET state = ?, lease_owner = ?, lease_until = ?, fence = fence + 1
		WHERE id = (
			SELECT j.id FROM job j
			WHERE ((j.state IN (?, ?) AND j.next_run_at <= ?) OR (j.state = ? AND j.lease_until < ?))
			  AND NOT EXISTS (SELECT 1 FROM job o WHERE o.tenant = j.tenant AND o.account = j.account
			                  AND o.id <> j.id AND o.state = ? AND o.lease_until >= ?)
			ORDER BY j.next_run_at, j.rowid LIMIT 1)
		RETURNING fence, `+cols,
		Running, owner, now+int64(lease/time.Second), Queued, Waiting, now, Running, now, Running, now)
	job, err := scan(prefixedRow{row, &fence})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &Claim{Job: job, s: s, fence: fence, lease: lease}, nil
}

type prefixedRow = prefixed

// Store returns the store the job was claimed from.
func (c *Claim) Store() *Store { return c.s }

// Tx runs fn in a transaction that commits only while the claim still holds
// the job. It also extends the lease.
func (c *Claim) Tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := c.s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE job SET lease_until = ? WHERE id = ? AND fence = ? AND state = ?`,
		c.s.now().Unix()+int64(c.lease/time.Second), c.Job.ID, c.fence, Running)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrLostLease
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Held says whether the claim still holds the job: no one took it over, and
// the lease has not run out. Check it directly before what cannot be undone.
func (c *Claim) Held(ctx context.Context) error {
	var n int
	err := c.s.db.QueryRowContext(ctx, `SELECT count(*) FROM job WHERE id = ? AND fence = ? AND state = ? AND lease_until >= ?`,
		c.Job.ID, c.fence, Running, c.s.now().Unix()).Scan(&n)
	if err == nil && n != 1 {
		return ErrLostLease
	}
	return err
}

// Reload reads the job again.
func (c *Claim) Reload(ctx context.Context) error {
	j, found, err := c.s.Get(ctx, c.Job.Tenant, c.Job.ID)
	if err != nil {
		return err
	}
	if !found {
		return ErrLostLease
	}
	c.Job = j
	return nil
}

// CancelRequested reports whether the owner asked to stop.
func (c *Claim) CancelRequested(ctx context.Context) (bool, error) {
	var asked bool
	err := c.s.db.QueryRowContext(ctx, `SELECT cancel_requested FROM job WHERE id = ?`, c.Job.ID).Scan(&asked)
	return asked, err
}

// Wait releases the job until the given time. A job whose owner asked to
// stop while it was held ends here instead.
func (c *Claim) Wait(ctx context.Context, until time.Time, reason string) error {
	return c.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE job SET next_run_at = ?, lease_owner = '', lease_until = 0,
			state = CASE WHEN cancel_requested = 1 THEN ? ELSE ? END,
			reason = CASE WHEN cancel_requested = 1 THEN 'cancelled' ELSE ? END,
			finished_at = CASE WHEN cancel_requested = 1 THEN ? ELSE 0 END
			WHERE id = ?`, until.Unix(), Cancelled, Waiting, reason, c.s.now().Unix(), c.Job.ID)
		return err
	})
}

// Fail records one failed attempt and releases the job until the given
// time, or ends it as Failed when limit attempts have failed in a row.
func (c *Claim) Fail(ctx context.Context, until time.Time, reason string, limit int) error {
	return c.Tx(ctx, func(tx *sql.Tx) error {
		now := c.s.now().Unix()
		_, err := tx.ExecContext(ctx, `UPDATE job SET failures = failures + 1, lease_owner = '', lease_until = 0,
			reason = CASE WHEN cancel_requested = 1 THEN 'cancelled' ELSE ? END,
			state = CASE WHEN cancel_requested = 1 THEN ? WHEN failures + 1 >= ? THEN ? ELSE ? END,
			finished_at = CASE WHEN cancel_requested = 1 OR failures + 1 >= ? THEN ? ELSE 0 END,
			next_run_at = ? WHERE id = ?`,
			reason, Cancelled, limit, Failed, Waiting, limit, now, until.Unix(), c.Job.ID)
		return err
	})
}

// Finish ends the job in a final state.
func (c *Claim) Finish(ctx context.Context, state, reason string) error {
	return c.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE job SET state = ?, reason = ?, finished_at = ?, lease_owner = '', lease_until = 0
			WHERE id = ?`, state, reason, c.s.now().Unix(), c.Job.ID)
		return err
	})
}

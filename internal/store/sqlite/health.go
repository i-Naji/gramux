package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync/atomic"

	lite "modernc.org/sqlite"
)

// health remembers whether the writer's last transaction failed for a reason
// of the database: a full disk, a read-only file, an I/O error or a damaged
// file. A constraint, a busy caller or a cancelled context says nothing about
// the database. The next transaction that works clears it.
type health struct{ failed atomic.Bool }

// SQLite's primary result codes for those reasons.
const (
	codeReadonly = 8
	codeIOErr    = 10
	codeCorrupt  = 11
	codeFull     = 13
	codeCantOpen = 14
	codeNotADB   = 26
)

func (h *health) note(err error) {
	if err == nil {
		h.failed.Store(false)
		return
	}
	var e *lite.Error
	if !errors.As(err, &e) {
		return
	}
	switch e.Code() & 0xff {
	case codeReadonly, codeIOErr, codeCorrupt, codeFull, codeCantOpen, codeNotADB:
		h.failed.Store(true)
	}
}

// PingContext reports whether the database can be used: the last write did not
// fail for a reason of the database, and a read connection answers. It never
// waits for the writer.
func (d *DB) PingContext(ctx context.Context) error {
	if d.health != nil && d.health.failed.Load() {
		return errors.New("the last write failed: the disk is full or the database is read-only or damaged")
	}
	return d.reader.PingContext(ctx)
}

// tracked opens the writer's pool so that h hears of each statement and commit.
func tracked(dsn string, h *health) (*sql.DB, error) {
	probe, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	drv := probe.Driver()
	_ = probe.Close()
	return sql.OpenDB(trackingConnector{drv, dsn, h}), nil
}

type trackingConnector struct {
	drv driver.Driver
	dsn string
	h   *health
}

func (c trackingConnector) Connect(context.Context) (driver.Conn, error) {
	cn, err := c.drv.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &trackConn{cn, c.h}, nil
}

func (c trackingConnector) Driver() driver.Driver { return c.drv }

// trackConn passes everything to the driver's connection, and tells h how
// statements and transactions ended.
type trackConn struct {
	driver.Conn
	h *health
}

func (c *trackConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	st, err := c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, q)
	if err != nil {
		return nil, err
	}
	return trackStmt{st, c.h}, nil
}

// trackStmt tells h how an executed statement ended. A statement that reads
// goes through untouched.
type trackStmt struct {
	driver.Stmt
	h *health
}

func (s trackStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	r, err := s.Stmt.(driver.StmtExecContext).ExecContext(ctx, args)
	s.h.note(err)
	return r, err
}

func (s trackStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return s.Stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
}

func (c *trackConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	r, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, q, args)
	c.h.note(err)
	return r, err
}

func (c *trackConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}

func (c *trackConn) BeginTx(ctx context.Context, o driver.TxOptions) (driver.Tx, error) {
	t, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, o)
	if err != nil {
		c.h.note(err)
		return nil, err
	}
	return trackTx{t, c.h}, nil
}

func (c *trackConn) Ping(ctx context.Context) error {
	if p, ok := c.Conn.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *trackConn) ResetSession(ctx context.Context) error {
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *trackConn) IsValid() bool {
	v, ok := c.Conn.(driver.Validator)
	return !ok || v.IsValid()
}

type trackTx struct {
	driver.Tx
	h *health
}

func (t trackTx) Commit() error {
	err := t.Tx.Commit()
	t.h.note(err)
	return err
}

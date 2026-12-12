// Package testkit holds what the tests of several packages share: a clock
// they move by hand, a fresh database, and a wait for something to happen.
package testkit

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// Start is when every test clock starts.
var Start = time.Date(2026, 12, 9, 20, 30, 0, 0, time.UTC)

// Clock is a time that moves only when a test moves it.
type Clock struct {
	mu sync.Mutex
	t  time.Time
}

// NewClock returns a clock at Start.
func NewClock() *Clock { return &Clock{t: Start} }

// Now is the clock's time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

// Add moves the clock on.
func (c *Clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// Set puts the clock at a time.
func (c *Clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// DB opens a new service database in the test's folder and closes it at
// the end of the test.
func DB(t testing.TB) *sqlite.DB {
	t.Helper()
	return DBAt(t, filepath.Join(t.TempDir(), "service.db"))
}

// DBAt opens the service database at path and closes it at the end of the
// test.
func DBAt(t testing.TB, path string) *sqlite.DB {
	t.Helper()
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// Eventually waits up to five seconds for ok, and fails the test if it
// never holds.
func Eventually(t testing.TB, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never happened: %s", what)
}

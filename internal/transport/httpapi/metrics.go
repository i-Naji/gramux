package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
)

// Meter counts what the service does, for /metrics and /admin/status. It
// holds numbers and codes only: no token, no text, no name of a chat, no
// phone number. Accounts are told apart by a number that /admin/status
// explains. A nil Meter counts nothing.
type Meter struct {
	// Queue, WAL, ChatList, Ended and Grants are read when asked; any may be nil.
	Queue    func(ctx context.Context) int
	WAL      func() int64
	ChatList func(ctx context.Context, a engine.Account) string
	Ended    func(a engine.Account) *engine.LoginEnded
	Grants   func() []policy.Grant // all accesses there are now

	mu       sync.Mutex
	calls    map[[3]string]*stat // tool, outcome
	telegram map[string]int      // method
	accounts map[engine.Account]*acct
	order    []engine.Account
	workerAt time.Time // since when the job worker has been failing
	now      func() time.Time
}

type stat struct {
	n   int
	sum time.Duration
}

type acct struct {
	n          int
	up         bool
	since      time.Time
	reconnects int
	updated    time.Time
	lastError  string
	floods     []time.Time
}

// NewMeter returns a meter that reads the time from now.
func NewMeter(now func() time.Time) *Meter {
	return &Meter{calls: map[[3]string]*stat{}, telegram: map[string]int{}, accounts: map[engine.Account]*acct{}, now: now}
}

func (m *Meter) account(a engine.Account) *acct {
	s := m.accounts[a]
	if s == nil {
		s = &acct{n: len(m.order) + 1}
		m.accounts[a] = s
		m.order = append(m.order, a)
	}
	return s
}

// Call counts one answered tool call. tool is a registered name; account is
// the account it named, or "".
func (m *Meter) Call(tenant, account, tool, outcome string, d time.Duration) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	k := [3]string{tool, outcome}
	s := m.calls[k]
	if s == nil {
		s = &stat{}
		m.calls[k] = s
	}
	s.n++
	s.sum += d
	if account != "" && outcome != "ok" {
		a := m.account(engine.Account{Tenant: tenant, User: account})
		a.lastError = outcome
		if outcome == "flood_wait" {
			a.floods = append(a.floods, m.now())
		}
	}
}

// Telegram counts a request to Telegram by its method. A flood wait that
// reached the caller is counted for the account.
func (m *Meter) Telegram(a engine.Account, method string, flood bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.telegram[method]++
	if flood {
		s := m.account(a)
		s.floods = append(s.floods, m.now())
		s.lastError = "flood_wait"
	}
}

// Connection notes that an account's connection came up or went away.
func (m *Meter) Connection(a engine.Account, up bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.account(a)
	if up && !s.since.IsZero() {
		s.reconnects++
	}
	s.up, s.since = up, m.now()
}

// Update notes that an update of the account was applied.
func (m *Meter) Update(a engine.Account) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.account(a).updated = m.now()
}

// Worker notes how the job worker stands: failing, or well.
func (m *Meter) Worker(failing bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case !failing:
		m.workerAt = time.Time{}
	case m.workerAt.IsZero():
		m.workerAt = m.now()
	}
}

// workerDown says the job worker has been failing for over a minute.
func (m *Meter) workerDown() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.workerAt.IsZero() && m.now().Sub(m.workerAt) > time.Minute
}

// view is what is known of an account, with its flood waits of the last hour.
type view struct {
	acct
	floods int
}

func (m *Meter) view(a engine.Account) (view, bool) {
	if m == nil {
		return view{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.accounts[a]
	if s == nil {
		return view{}, false
	}
	cut := m.now().Add(-time.Hour)
	kept := s.floods[:0]
	for _, t := range s.floods {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	s.floods = kept
	return view{acct: *s, floods: len(kept)}, true
}

// Handler serves the numbers in Prometheus text form.
func (m *Meter) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		m.mu.Lock()
		keys := make([][3]string, 0, len(m.calls))
		for k := range m.calls {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return fmt.Sprint(keys[i]) < fmt.Sprint(keys[j]) })
		b.WriteString("# TYPE gramux_calls_total counter\n# TYPE gramux_call_seconds_sum counter\n")
		for _, k := range keys {
			s := m.calls[k]
			fmt.Fprintf(&b, "gramux_calls_total{tool=%q,outcome=%q} %d\n", k[0], k[1], s.n)
			fmt.Fprintf(&b, "gramux_call_seconds_sum{tool=%q,outcome=%q} %g\n", k[0], k[1], s.sum.Seconds())
		}
		methods := make([]string, 0, len(m.telegram))
		for k := range m.telegram {
			methods = append(methods, k)
		}
		sort.Strings(methods)
		b.WriteString("# TYPE gramux_telegram_calls_total counter\n")
		for _, k := range methods {
			fmt.Fprintf(&b, "gramux_telegram_calls_total{method=%q} %d\n", k, m.telegram[k])
		}
		b.WriteString("# TYPE gramux_account_up gauge\n# TYPE gramux_reconnects_total counter\n# TYPE gramux_flood_waits_hour gauge\n")
		cut := m.now().Add(-time.Hour)
		for _, a := range m.order {
			s := m.accounts[a]
			up, floods := 0, 0
			if s.up {
				up = 1
			}
			for _, t := range s.floods {
				if t.After(cut) {
					floods++
				}
			}
			fmt.Fprintf(&b, "gramux_account_up{account=\"%d\"} %d\ngramux_reconnects_total{account=\"%d\"} %d\ngramux_flood_waits_hour{account=\"%d\"} %d\n",
				s.n, up, s.n, s.reconnects, s.n, floods)
		}
		m.mu.Unlock()
		fmt.Fprintf(&b, "# TYPE gramux_goroutines gauge\ngramux_goroutines %d\n", runtime.NumGoroutine())
		if m.Queue != nil {
			fmt.Fprintf(&b, "# TYPE gramux_jobs_queued gauge\ngramux_jobs_queued %d\n", m.Queue(r.Context()))
		}
		if m.WAL != nil {
			fmt.Fprintf(&b, "# TYPE gramux_wal_bytes gauge\ngramux_wal_bytes %d\n", m.WAL())
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte(b.String()))
	})
}

// FileSize is the size of the file at path, or 0: for Meter.WAL.
func FileSize(path string) func() int64 {
	return func() int64 {
		st, err := os.Stat(path)
		if err != nil {
			return 0
		}
		return st.Size()
	}
}

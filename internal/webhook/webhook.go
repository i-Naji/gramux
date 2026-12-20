// Package webhook posts an account's changes to addresses the owner set in
// the config. Agents cannot add or change a webhook.
//
// Delivery is at least once: a batch is posted again until the receiver
// answers 2xx, and the cursor moves on only then. A receiver that is away
// longer than the change log keeps gets a reset instead of the lost
// changes, never silence. Each delivery is signed with the hook's secret.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/recovery"
)

// Hook is one webhook.
type Hook struct {
	Name    string
	URL     string
	Secret  []byte
	Account engine.Account
	// Chats are the chats whose changes are posted; "*" is every chat but the one
	// with login codes, as policy.Takes has it.
	Chats []string
	// Kinds are the kinds of change posted; none is every kind.
	Kinds []string
}

func (h Hook) keeps(chat string) bool { return policy.Takes(h.Chats, chat) }

func (h Hook) wants(c engine.Change) bool {
	if c.Kind == engine.ChangeGap && c.Chat == "" {
		return true // a loss anywhere concerns every hook
	}
	if len(h.Kinds) == 0 {
		return true
	}
	for _, k := range h.Kinds {
		if k == c.Kind || k == engine.ChangeGap && c.Kind == engine.ChangeGap {
			return true
		}
	}
	return false
}

// Delivery is the body of a post.
type Delivery struct {
	Hook    string          `json:"hook"`
	Account string          `json:"account"`
	ID      string          `json:"delivery_id"` // the same on every attempt
	Reset   string          `json:"reset,omitempty"`
	Changes []engine.Change `json:"changes"`
}

// Runner posts the changes of its hooks.
type Runner struct {
	Feed   engine.ChangeFeed
	Hooks  []Hook
	Client *http.Client
	Log    *slog.Logger
	Now    func() time.Time
	// Admit lets in one post, which goes on for some time when the service
	// stops. Nil lets every post in until ctx ends.
	Admit func(ctx context.Context) (_ context.Context, end func(), err error)
	// Wait is how long one look at the feed waits; zero means 45 seconds.
	Wait time.Duration
	// Backoff is the first pause after a failure; it doubles up to a
	// minute. Zero means a second.
	Backoff time.Duration
}

// Run posts until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, h := range r.Hooks {
		wg.Go(func() { r.run(ctx, h) })
	}
	wg.Wait()
}

func (r *Runner) run(ctx context.Context, h Hook) {
	wait, first := r.Wait, r.Backoff
	if wait <= 0 {
		wait = 45 * time.Second
	}
	if first <= 0 {
		first = time.Second
	}
	pause := first
	failed := func(what string, err error) {
		r.Log.Warn("webhook "+what, "hook", h.Name, "err", err, "retry_in", pause)
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
		pause = min(2*pause, time.Minute)
	}
	cursor := ""
	// The cursor moves on only once its changes are delivered, so a round
	// that fails, or panics, is made again.
	round := func() error {
		page, err := r.Feed.Changes(ctx, h.Account, cursor, h.keeps, wait, 100)
		if err != nil {
			return err
		}
		id := h.Name + "/" + cursor
		if cursor == "" {
			// The feed starts from now: what changed while the service
			// was not running cannot be told.
			page.Reset, id = "started", h.Name+"/start/"+page.Cursor
		}
		d := Delivery{Hook: h.Name, Account: h.Account.String(), ID: id, Reset: page.Reset, Changes: []engine.Change{}}
		for _, c := range page.Changes {
			if h.wants(c) {
				d.Changes = append(d.Changes, c)
			}
		}
		for len(d.Changes) > 0 || d.Reset != "" {
			err := r.post(ctx, h, d)
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				return err
			}
			failed("delivery failed", err)
		}
		cursor, pause = page.Cursor, first
		return nil
	}
	for ctx.Err() == nil {
		if err := recovery.Do(r.Log, "webhook "+h.Name, round); err != nil && ctx.Err() == nil {
			failed("cannot read changes", err)
		}
	}
}

// Sign is the signature of a body sent at a time: hex HMAC-SHA256 over
// "time.body" with the hook's secret.
func Sign(secret []byte, at string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(at))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func (r *Runner) post(ctx context.Context, h Hook, d Delivery) error {
	body, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if r.Admit != nil {
		var end func()
		if ctx, end, err = r.Admit(ctx); err != nil {
			return err
		}
		defer end()
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	at := strconv.FormatInt(now().Unix(), 10)
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "gramux-webhook")
	req.Header.Set("X-Gramux-Delivery", d.ID)
	req.Header.Set("X-Gramux-Timestamp", at)
	req.Header.Set("X-Gramux-Signature", Sign(h.Secret, at, body))
	client := r.Client
	if client == nil {
		client = http.DefaultClient
	}
	// A redirect is not followed: it would send the signed body to an address
	// the owner did not name. It counts as a failed delivery.
	once := *client
	once.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := once.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("the receiver answered %s", res.Status)
	}
	r.Log.Info("webhook delivered", "hook", h.Name, "changes", len(d.Changes), "reset", d.Reset)
	return nil
}

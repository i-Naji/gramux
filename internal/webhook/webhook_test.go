package webhook_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/webhook"
)

// feed serves one account's log.
type feed struct{ log *engine.ChangeLog }

func (f feed) Changes(ctx context.Context, _ engine.Account, cursor string, keep func(string) bool, wait time.Duration, limit int) (engine.ChangePage, error) {
	return f.log.Wait(ctx, cursor, keep, wait, limit)
}

type receiver struct {
	mu       sync.Mutex
	got      []webhook.Delivery
	fails    int // answer 500 this many times first
	attempts int
	badSig   bool
}

func (r *receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts++
	if webhook.Sign([]byte("0123456789abcdef!"), req.Header.Get("X-Gramux-Timestamp"), body) != req.Header.Get("X-Gramux-Signature") {
		r.badSig = true
	}
	if r.fails > 0 {
		r.fails--
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var d webhook.Delivery
	_ = json.Unmarshal(body, &d)
	if d.ID != req.Header.Get("X-Gramux-Delivery") {
		r.badSig = true
	}
	r.got = append(r.got, d)
}

func (r *receiver) deliveries() []webhook.Delivery {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]webhook.Delivery(nil), r.got...)
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("not in time")
}

func TestChangesArePostedSignedAndRetried(t *testing.T) {
	rec := &receiver{fails: 2}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	log := engine.NewChangeLog(50)
	r := &webhook.Runner{Feed: feed{log}, Log: slog.New(slog.DiscardHandler), Wait: 50 * time.Millisecond, Backoff: 10 * time.Millisecond,
		Hooks: []webhook.Hook{{Name: "n8n", URL: srv.URL, Secret: []byte("0123456789abcdef!"), Account: engine.Account{Tenant: "home", User: "qr"},
			Chats: []string{"user:1"}, Kinds: []string{engine.ChangeNew}}}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	// The first delivery says it started, after two failed attempts.
	eventually(t, func() bool { return len(rec.deliveries()) == 1 })
	if d := rec.deliveries()[0]; d.Reset != "started" || d.Hook != "n8n" || d.Account != "home/qr" {
		t.Errorf("first delivery: %+v", d)
	}
	log.Add(
		engine.Change{Kind: engine.ChangeNew, Chat: "user:1", Message: &engine.ChatMessage{ID: 5, Text: "hello"}},
		engine.Change{Kind: engine.ChangeEdit, Chat: "user:1", Message: &engine.ChatMessage{ID: 5, Text: "hello!"}},
		engine.Change{Kind: engine.ChangeNew, Chat: "user:2", Message: &engine.ChatMessage{ID: 6, Text: "not for the hook"}},
		engine.Change{Kind: engine.ChangeGap, Reason: "too_long"},
	)
	eventually(t, func() bool { return len(rec.deliveries()) == 2 })
	cancel()
	<-done
	d := rec.deliveries()[1]
	if len(d.Changes) != 2 || d.Changes[0].Message.Text != "hello" || d.Changes[1].Kind != engine.ChangeGap {
		t.Errorf("delivered: %+v", d.Changes)
	}
	if rec.badSig || rec.attempts != 4 {
		t.Errorf("bad signature %v, %d attempts", rec.badSig, rec.attempts)
	}
}

// stumbling panics on its second look.
type stumbling struct {
	feed
	looks *atomic.Int32
}

func (s stumbling) Changes(ctx context.Context, a engine.Account, cursor string, keep func(string) bool, wait time.Duration, limit int) (engine.ChangePage, error) {
	if s.looks.Add(1) == 2 {
		panic("odd change")
	}
	return s.feed.Changes(ctx, a, cursor, keep, wait, limit)
}

func TestAPanicInAWebhookLosesNoChange(t *testing.T) {
	rec := &receiver{}
	srv := httptest.NewServer(rec)
	defer srv.Close()
	log, looks := engine.NewChangeLog(50), &atomic.Int32{}
	r := &webhook.Runner{Feed: stumbling{feed{log}, looks}, Log: slog.New(slog.DiscardHandler), Wait: 50 * time.Millisecond, Backoff: 200 * time.Millisecond,
		Hooks: []webhook.Hook{{Name: "n8n", URL: srv.URL, Secret: []byte("0123456789abcdef!"), Chats: []string{"*"}}}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	eventually(t, func() bool { return len(rec.deliveries()) == 1 && looks.Load() == 2 })
	log.Add(engine.Change{Kind: engine.ChangeNew, Chat: "user:1", Message: &engine.ChatMessage{ID: 5, Text: "hello"}})
	eventually(t, func() bool { return len(rec.deliveries()) == 2 })
	cancel()
	<-done
	if d := rec.deliveries()[1]; d.Reset != "" || len(d.Changes) != 1 || d.Changes[0].Message.Text != "hello" {
		t.Errorf("after the panic: %+v", d)
	}
}

func TestARedirectIsAFailedDeliveryAndTheSecondAddressGetsNothing(t *testing.T) {
	second := &receiver{}
	target := httptest.NewServer(second)
	defer target.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer first.Close()
	log := engine.NewChangeLog(50)
	r := &webhook.Runner{Feed: feed{log}, Log: slog.New(slog.DiscardHandler), Wait: 20 * time.Millisecond, Backoff: 10 * time.Millisecond,
		Hooks: []webhook.Hook{{Name: "n8n", URL: first.URL, Secret: []byte("0123456789abcdef!"), Account: engine.Account{Tenant: "home", User: "qr"},
			Chats: []string{"*"}, Kinds: []string{engine.ChangeNew}}}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	time.Sleep(300 * time.Millisecond)
	cancel()
	<-done
	if second.attempts != 0 {
		t.Errorf("the redirect target got %d requests", second.attempts)
	}
}

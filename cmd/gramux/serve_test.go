package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/state"
	"github.com/i-Naji/gramux/internal/format"
	"github.com/i-Naji/gramux/internal/journal"
	"github.com/i-Naji/gramux/internal/policy"
)

// stopWorld is a service with one access, and the order in which things end.
type stopWorld struct {
	t     *testing.T
	inst  *instance
	cfg   *config.Config
	token string
	url   string
	stop  func()
	ended chan error

	mu     sync.Mutex
	events []string
}

func (w *stopWorld) note(what string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.events = append(w.events, what)
}

func (w *stopWorld) order() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Join(w.events, ", ")
}

// startForStop builds a service on the fixture, lets prepare change it, and
// serves.
func startForStop(t *testing.T, prepare func(w *stopWorld)) *stopWorld {
	t.Helper()
	token, hash, err := config.NewToken()
	if err != nil {
		t.Fatal(err)
	}
	path, _ := writeConfig(t, config.EngineFixture, map[string]any{"tokens": []map[string]any{{"name": "r", "sha256": hash, "tenant": "T1", "accounts": []string{"U1"},
		"scopes": []string{"interact", "send", "read", "chats", "accounts"}, "bots": []string{"@shop_bot"}, "send_to": []string{"user:502"}, "read_chats": []string{"user:501"}}}})
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := build(t.Context(), cfg, func(string) string { return "" }, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	w := &stopWorld{t: t, inst: inst, cfg: cfg, token: token, ended: make(chan error, 1)}
	inst.telegram = func(ctx context.Context) error { <-ctx.Done(); w.note("disconnected"); return ctx.Err() }
	release := inst.release
	inst.release = func() { w.note("unlocked"); release() }
	if prepare != nil {
		prepare(w)
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.stop = cancel
	t.Cleanup(cancel)
	url := make(chan string, 1)
	go func() {
		w.ended <- inst.run(ctx, cfg, make(chan os.Signal), func(_ context.Context, u string) error { url <- u; return nil })
	}()
	select {
	case w.url = <-url:
	case err := <-w.ended:
		t.Fatalf("serve: %v", err)
	}
	return w
}

// call asks for a tool and returns what came back.
func (w *stopWorld) call(tool string, args map[string]any) string {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	req, _ := http.NewRequest("POST", w.url+"/mcp?tools=all", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+w.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
	if err != nil {
		return "client error: " + err.Error()
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.Status + " " + string(raw)
}

func TestAStopWithAWaitingClientIsQuickAndClean(t *testing.T) {
	w := startForStop(t, nil)
	answer := make(chan string, 1)
	go func() {
		answer <- w.call("bot_read", map[string]any{"account": "U1", "bot": "@shop_bot", "after_id": 999999, "wait_seconds": 20})
	}()
	// A client with a session holds a stream open.
	open := make(chan int, 1)
	go func() {
		do := func(method, id, body string) *http.Response {
			req, _ := http.NewRequest(method, w.url+"/mcp/session", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+w.token)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if id != "" {
				req.Header.Set("Mcp-Session-Id", id)
			}
			res, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
			if err != nil {
				t.Error(err)
				return &http.Response{Header: http.Header{}, Body: http.NoBody}
			}
			return res
		}
		r := do("POST", "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
		_, _ = io.Copy(io.Discard, r.Body)
		id := r.Header.Get("Mcp-Session-Id")
		do("POST", id, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		open <- do("GET", id, "").StatusCode
	}()
	if got := <-open; got != http.StatusOK {
		t.Errorf("the stream: %d", got)
	}
	select {
	case a := <-answer:
		t.Fatalf("the wait did not wait: %s", a)
	case <-time.After(300 * time.Millisecond):
	}
	began := time.Now()
	w.stop()
	err := <-w.ended
	if took := time.Since(began); err != nil || took > time.Second {
		t.Errorf("it stopped after %v with %v", took, err)
	}
	if a := <-answer; !strings.HasPrefix(a, "200") || !strings.Contains(a, `\"messages\":[]`) || strings.Contains(a, `"isError":true`) {
		t.Errorf("the client got %s", a)
	}
	if got := w.order(); got != "disconnected, unlocked" {
		t.Errorf("order: %s", got)
	}
}

type chatting = engine.Chats

// slowChats takes its time with a send.
type slowChats struct {
	chatting
	w             *stopWorld
	began, finish chan struct{}
	cut           chan error
}

func (s *slowChats) SendTo(ctx context.Context, a engine.Account, chat string, id int64, text string, o engine.SendOptions) (int, error) {
	close(s.began)
	select {
	case <-s.finish:
	case <-ctx.Done():
		s.cut <- ctx.Err()
		return 0, ctx.Err()
	}
	s.w.note("sent")
	return s.chatting.SendTo(ctx, a, chat, id, text, o)
}

func slow(w *stopWorld) *slowChats {
	s := &slowChats{w: w, chatting: w.inst.svc.Chats, began: make(chan struct{}), finish: make(chan struct{}), cut: make(chan error, 1)}
	w.inst.svc.Chats = s
	return s
}

func TestASendInFlightFinishesBeforeTheConnectionCloses(t *testing.T) {
	var s *slowChats
	w := startForStop(t, func(w *stopWorld) { s = slow(w) })
	answer := make(chan string, 1)
	go func() {
		answer <- w.call("send", map[string]any{"account": "U1", "chat": "user:502", "text": "hi", "idempotency_key": "k"})
	}()
	<-s.began
	w.stop()
	time.Sleep(100 * time.Millisecond)
	close(s.finish)
	if err := <-w.ended; err != nil {
		t.Error(err)
	}
	if a := <-answer; !strings.Contains(a, `\"state\":\"done\"`) {
		t.Errorf("the client got %s", a)
	}
	if got := w.order(); got != "sent, disconnected, unlocked" {
		t.Errorf("order: %s", got)
	}
}

// cards is a bot that shows approval cards.
type cards struct {
	app.BotWriter
	mu    sync.Mutex
	texts []string
	data  string // of the approve button of the last card
}

func (c *cards) SendTo(_ context.Context, _ engine.Account, _ string, _ int64, text string, o engine.SendOptions) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.texts = append(c.texts, text)
	if len(o.Buttons) > 0 {
		c.data = o.Buttons[0][0].Data
	}
	return 77, nil
}

func (c *cards) BotEdit(_ context.Context, _ engine.Account, _ string, _ int, text string, _ []format.Entity, _ [][]engine.OutButton) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.texts = append(c.texts, text)
	return nil
}

func (c *cards) BotChat(engine.Account) string { return "user:900" }

func (c *cards) last() (text, data string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.texts[len(c.texts)-1], c.data
}

func TestAnApprovedWriteFinishesBeforeTheDatabaseCloses(t *testing.T) {
	var s *slowChats
	shown := &cards{}
	bot := engine.Account{Tenant: "T1", User: "bot"}
	w := startForStop(t, func(w *stopWorld) {
		s = slow(w)
		svc, st := w.inst.svc, state.New(w.inst.db)
		if err := st.SetBotOwner(t.Context(), bot, state.Owner{ID: 42, PairedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
		svc.Approvals, svc.ApprovalBots = approval.New(w.inst.db, time.Now), map[string]engine.Account{"T1": bot}
		svc.BotWriter, svc.BotStore, svc.BotID = shown, botstore.New(w.inst.db, time.Now), func(engine.Account) int64 { return 900 }
		p, err := svc.Authority.Authenticate(w.token)
		if err != nil {
			t.Fatal(err)
		}
		g := p.Grant
		g.Approve = []string{"send"}
		svc.Authority = approving{svc.Authority, g}
	})
	p, err := w.inst.svc.Authority.Authenticate(w.token)
	if err != nil {
		t.Fatal(err)
	}
	res, err := w.inst.svc.ChatSend(policy.WithPrincipal(t.Context(), p), p.Grant, "U1", "user:502", app.ChatSendRequest{Text: "hi", IdempotencyKey: "k"})
	if err != nil || res.State != app.PendingApproval {
		t.Fatalf("%+v %v", res, err)
	}
	_, data := shown.last()
	if err := w.inst.work.Go("press", func(ctx context.Context) {
		w.inst.svc.HandlePress(ctx, bot, botstore.Press{Chat: "user:42", FromID: "user:42", Message: 77, Data: data})
	}); err != nil {
		t.Fatal(err)
	}
	<-s.began
	w.stop()
	time.Sleep(100 * time.Millisecond)
	close(s.finish)
	if err := <-w.ended; err != nil {
		t.Error(err)
	}
	if got := w.order(); got != "sent, disconnected, unlocked" {
		t.Errorf("order: %s", got)
	}
	if text, _ := shown.last(); !strings.Contains(text, "Approved and done") {
		t.Errorf("the card says %q", text)
	}
	cfg := *w.cfg
	again, err := openDatabase(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if r, err := approval.New(again, time.Now).Get(t.Context(), res.ApprovalID); err != nil || r.State != approval.Done {
		t.Errorf("on record: %+v %v", r, err)
	}
}

// approving gives one token writes that wait for the owner.
type approving struct {
	policy.Authority
	g policy.Grant
}

func (a approving) Authenticate(token string) (policy.Principal, error) {
	p, err := a.Authority.Authenticate(token)
	p.Grant = a.g
	return p, err
}

func (a approving) Current(ctx context.Context, tenant, credential string) (policy.Grant, error) {
	_, err := a.Authority.Current(ctx, tenant, credential)
	return a.g, err
}

func TestNothingStartsWhileStopping(t *testing.T) {
	var s *slowChats
	w := startForStop(t, func(w *stopWorld) { s = slow(w) })
	first := make(chan string, 1)
	go func() {
		first <- w.call("send", map[string]any{"account": "U1", "chat": "user:502", "text": "first", "idempotency_key": "1"})
	}()
	<-s.began
	w.stop()
	for !w.inst.work.Stopping() {
		time.Sleep(time.Millisecond)
	}
	for tool, args := range map[string]map[string]any{
		"send": {"account": "U1", "chat": "user:502", "text": "second", "idempotency_key": "2"}, "read": {"account": "U1", "chat": "user:501"},
	} {
		if a := w.call(tool, args); !strings.Contains(a, "stopping: ") || !strings.Contains(a, `"isError":true`) {
			t.Errorf("%s: %s", tool, a)
		}
	}
	res, err := http.Get(w.url + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(raw), "stopping") {
		t.Errorf("readyz: %d %s", res.StatusCode, raw)
	}
	if err := w.inst.work.Go("job", func(context.Context) { t.Error("a job began") }); !errors.Is(err, app.ErrStopping) {
		t.Errorf("a job: %v", err)
	}
	if _, err := w.inst.reload(t.Context()); !errors.Is(err, app.ErrStopping) {
		t.Errorf("a reload: %v", err)
	}
	close(s.finish)
	if a := <-first; !strings.Contains(a, `\"state\":\"done\"`) {
		t.Errorf("the first: %s", a)
	}
	if err := <-w.ended; err != nil {
		t.Error(err)
	}
	if n := w.inst.fixture.SentTo("user:502"); n != 1 {
		t.Errorf("%d messages were sent", n)
	}
}

// A write that does not end in time is cut off. Nobody knows what came of it,
// and the journal says so.
func TestAWriteThatIsCutOffIsUncertain(t *testing.T) {
	defer func(d time.Duration) { writesTime = d }(writesTime)
	writesTime = 50 * time.Millisecond
	var s *slowChats
	w := startForStop(t, func(w *stopWorld) { s = slow(w) })
	answer := make(chan string, 1)
	go func() {
		answer <- w.call("send", map[string]any{"account": "U1", "chat": "user:502", "text": "hi", "idempotency_key": "k"})
	}()
	<-s.began
	w.stop()
	if err := <-w.ended; err != nil {
		t.Error(err)
	}
	if err := <-s.cut; !errors.Is(err, context.Canceled) {
		t.Errorf("it ended with %v", err)
	}
	if a := <-answer; !strings.Contains(a, `\"state\":\"uncertain\"`) {
		t.Errorf("the client got %s", a)
	}
	again, err := openDatabase(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	var state string
	var attempted int64
	if err := again.QueryRowContext(t.Context(), `SELECT state, attempted_at FROM bot_action WHERE idem_key = 'k'`).Scan(&state, &attempted); err != nil || state != journal.Reserved || attempted == 0 {
		t.Errorf("on record: %s, attempted %d, %v", state, attempted, err)
	}
}

// However far a start came, it leaves the database to the next one.
func TestAStartThatFailsLetsGoOfTheDatabase(t *testing.T) {
	path, _ := writeConfig(t, config.EngineFixture)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Webhooks = []config.Webhook{{Name: "h", URL: "https://example.org", SecretFile: "/nowhere", Account: "U1"}}
	if _, err := build(t.Context(), cfg, func(string) string { return "" }, nil); err == nil || !strings.Contains(err.Error(), "secret_file") {
		t.Fatalf("a webhook without its secret: %v", err)
	}
	cfg.Webhooks = nil
	inst, err := build(t.Context(), cfg, func(string) string { return "" }, nil)
	if err != nil {
		t.Fatalf("the next start: %v", err)
	}
	_ = inst.close()
}

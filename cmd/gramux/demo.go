package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/i-Naji/gramux"
	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/botscript"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/fixture"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/journal"
	"github.com/i-Naji/gramux/internal/outbox"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/transport/httpapi"
	"github.com/i-Naji/gramux/internal/transport/mcpapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// inProcess sends requests straight to the handler: the demonstration opens
// no socket.
type inProcess struct {
	handler http.Handler
	token   string
}

type recorder struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) WriteHeader(code int)        { r.code = code }
func (r *recorder) Write(b []byte) (int, error) { return r.body.Write(b) }

func (t inProcess) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+t.token)
	rec := &recorder{header: http.Header{}, code: http.StatusOK}
	t.handler.ServeHTTP(rec, req)
	return &http.Response{
		StatusCode: rec.code, Status: http.StatusText(rec.code), Header: rec.header, Request: req,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Body: io.NopCloser(&rec.body), ContentLength: int64(rec.body.Len()),
	}, nil
}

// grants are the accesses of the demonstration by their tokens. They go
// through the same checks as those of a configuration.
type grants map[string]policy.Grant

func (g grants) Authenticate(token string) (policy.Principal, error) {
	grant, ok := g[token]
	if !ok {
		return policy.Principal{}, policy.ErrUnknownToken
	}
	return policy.Principal{Tenant: grant.Tenant, Access: grant.Name, Credential: config.StaticCredential + config.Hash(token), Grant: grant}, nil
}

func (g grants) Current(_ context.Context, tenant, credential string) (policy.Grant, error) {
	for token, grant := range g {
		if grant.Tenant == tenant && config.StaticCredential+config.Hash(token) == credential {
			return grant, nil
		}
	}
	return policy.Grant{}, policy.ErrUnknownToken
}

type demoWorld struct {
	out     io.Writer
	f       *fixture.Fixture
	eng     *fake.Engine
	svc     *app.Service
	runner  *jobs.Runner
	handler http.Handler
	clock   time.Time
	grants  grants
	owner   policy.Grant
}

const base = "http://gramux.invalid"

func (w *demoWorld) call(token, operation, id string, body any) (int, map[string]any, error) {
	var v any
	p, err := w.grants.Authenticate(token)
	if err != nil {
		return 0, nil, err
	}
	ctx, g := policy.WithPrincipal(context.Background(), p), p.Grant
	status := 200
	if operation == "research_start" {
		raw, _ := json.Marshal(body)
		var in app.Request
		if err = json.Unmarshal(raw, &in); err != nil {
			return 0, nil, err
		}
		v, _, err = w.svc.Start(ctx, g, in)
		status = 202
	} else {

		if operation == "research_result" {
			v, err = w.svc.Result(ctx, g, id)
		} else {
			v, err = w.svc.Status(ctx, g, id)
		}
	}
	if err != nil {
		return httpapi.Status(app.Code(err)), nil, nil
	}
	raw, _ := json.Marshal(v)
	var out map[string]any
	err = json.Unmarshal(raw, &out)
	return status, out, err
}

// settle runs the job to its end, moving the clock over its waits.
func (w *demoWorld) settle(ctx context.Context, id string) (app.Job, error) {
	for i := 0; i < 200; i++ {
		for {
			worked, err := w.runner.RunOne(ctx)
			if err != nil {
				return app.Job{}, err
			}
			if !worked {
				break
			}
		}
		job, err := w.svc.Status(ctx, w.owner, id)
		if err != nil {
			return job, err
		}
		switch job.State {
		case jobs.Done, jobs.Failed, jobs.Cancelled:
			return job, nil
		}
		if job.NextRun.After(w.clock) {
			w.clock = job.NextRun
		} else {
			w.clock = w.clock.Add(time.Second)
		}
	}
	return app.Job{}, fmt.Errorf("job %s did not finish", id)
}

func (w *demoWorld) request(sources ...string) map[string]any {
	return map[string]any{
		"account": "U1", "question": w.f.Question, "sources": sources, "terms": w.f.QueryTerms,
		"start": w.f.Start.Format(time.RFC3339), "end": w.f.EndExclusive.Format(time.RFC3339),
		"join": true, "deliver_to": app.SavedMessages,
	}
}

// scenario starts a fixture job, runs it and prints what a caller sees.
func (w *demoWorld) scenario(ctx context.Context, title string, req map[string]any) (string, error) {
	p := func(format string, args ...any) { fmt.Fprintf(w.out, format+"\n", args...) }
	before := len(w.eng.Delivered())
	p("\n== %s", title)
	p("request: sources %s; join allowed; deliver to Saved Messages", strings.Join(req["sources"].([]string), ", "))
	status, started, err := w.call("owner", "research_start", "", req)
	if err != nil {
		return "", err
	}
	id, _ := started["id"].(string)
	p("research_start -> %d, job %.8s, state %v", status, id, started["state"])
	if id == "" {
		return "", fmt.Errorf("the job was not accepted: %v", started)
	}
	job, err := w.settle(ctx, id)
	if err != nil {
		return "", err
	}
	delivery := job.Delivery.State
	if job.Delivery.Reason != "" {
		delivery += " (" + strings.ReplaceAll(job.Delivery.Reason, "_", " ") + ")"
	}
	p("research_status -> job: %s   research: %s   delivery: %s", job.State, job.ResearchStatus, delivery)
	code, result, err := w.call("owner", "research_result", id, nil)
	if err != nil {
		return "", err
	}
	found, _ := result["findings"].([]any)
	p("coverage:")
	rows, _ := result["coverage"].([]any)
	for _, row := range rows {
		c, _ := row.(map[string]any)
		line := fmt.Sprintf("  %-11v %v", c["source"], c["status"])
		if reason, _ := c["reason"].(string); reason != "" {
			line += " (" + strings.ReplaceAll(reason, "_", " ") + ")"
		}
		p("%s; join: %v; %v history pages, %v posts read", line, c["join"], c["history_pages"], c["records_read"])
	}
	p("findings: %d", len(found))
	p("result by pull: %d, %d findings", code, len(found))
	sent := w.eng.Delivered()[before:]
	p("Saved Messages of T1/U1 received %d message(s)", len(sent))
	for _, m := range sent {
		for _, line := range strings.Split(strings.TrimRight(m.Text, "\n"), "\n") {
			p("  | %s", line)
		}
	}
	return id, nil
}

func demo(ctx context.Context, out io.Writer) error {
	f, err := fixture.Parse(gramux.Fixture)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "gramux-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	db, err := sqlite.Open(filepath.Join(dir, "demo.db"))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	all := []string{policy.ScopeResearch, policy.ScopeJoin, policy.ScopeDeliver, policy.ScopeEvidence, policy.ScopeAccounts}
	w := &demoWorld{out: out, f: f, eng: fake.New(f), clock: f.Now,
		owner: policy.Grant{Name: "owner", Tenant: "T1", Accounts: []string{"U1"}, Scopes: all}}
	now := func() time.Time { return w.clock }
	store, limits := jobs.NewStore(db, now), app.DefaultLimits()
	w.svc = &app.Service{
		Jobs: store, Limits: limits, Now: now, Login: w.eng,
		Chats: w.eng, Actions: journal.NewStore(db, now),
		// The fixture bot answers at once; the demonstration does not wait.
		Pause:    func(context.Context, time.Duration) error { return nil },
		Accounts: map[engine.Account]bool{{Tenant: "T1", User: "U1"}: true, {Tenant: "T2", User: "U2"}: true},
	}
	w.runner = &jobs.Runner{
		Store: store, Owner: "demo", Lease: time.Minute, Retry: time.Second, MaxFailures: 5,
		Handler: &app.Worker{Research: w.eng, Outbox: outbox.New(db, now, 2*time.Minute), Limits: limits, Now: now},
	}
	w.grants = grants{
		"owner": w.owner,
		"agent": {Name: "agent", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeResearch}},
		"other": {Name: "other", Tenant: "T2", Accounts: []string{"U2"}, Scopes: all},
		"talker": {Name: "talker", Tenant: "T1", Accounts: []string{"U1"},
			Scopes: []string{policy.ScopeInteract}, Bots: []string{botscript.Username}},
	}
	w.svc.Authority = w.grants
	w.runner.Handler.(*app.Worker).Authority = w.grants
	w.handler = httpapi.New(w.svc, w.grants, mcpapi.New(w.svc), db)

	p := func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) }
	p("gramux demonstration on the pinned fixture")
	p("No network and no Telegram account: the engine is the fixture, the clock is the fixture's (%s).", f.Now.Format(time.RFC3339))
	p("Account T1/U1 can reach four channels: @a_channel (public), +invB, +invC (needs approval), +invD.")
	p("Question: %s", f.Question)
	p("Terms: %s   Window: %s to %s", strings.Join(f.QueryTerms, ", "), f.Start.Format(time.RFC3339), f.EndExclusive.Format(time.RFC3339))

	if _, err := w.scenario(ctx, "1. Completed: every named source is read", w.request("@a_channel", "+invB")); err != nil {
		return err
	}
	partial, err := w.scenario(ctx, "2. Partial: one source waits for approval", w.request("@a_channel", "+invB", "+invC"))
	if err != nil {
		return err
	}
	w.eng.RejectSends = true
	refused := w.request("@a_channel", "+invB", "+invC")
	refused["idempotency_key"] = "demo-refused"
	if _, err := w.scenario(ctx, "3. Failed delivery: Telegram refuses every send", refused); err != nil {
		return err
	}
	w.eng.RejectSends = false

	p("\n== Boundaries")
	if m, ok := f.Message("T1", "U1", "A", 102); ok {
		p("A post inside the window reads: %q", m.Text)
	}
	named := 0
	for call, n := range w.eng.CallCounts() {
		if strings.HasSuffix(call, ":D") {
			named += n
		}
	}
	p("  engine calls that name D: %d", named)
	sent := w.eng.Delivered()
	to := map[string]bool{}
	for _, m := range sent {
		to[m.Account.Tenant+"/"+m.Account.User] = true
	}
	var recipients []string
	for r := range to {
		recipients = append(recipients, r)
	}
	sort.Strings(recipients)
	p("  messages sent: %d, all to %s (Saved Messages; a request has no recipient field)", len(sent), strings.Join(recipients, ", "))
	read, _, err := w.call("other", "research_status", partial, nil)
	if err != nil {
		return err
	}
	start, _, err := w.call("other", "research_start", "", w.request("@a_channel"))
	if err != nil {
		return err
	}
	p("  another tenant's token: read %d, start %d", read, start)
	join, _, err := w.call("agent", "research_start", "", w.request("@a_channel"))
	if err != nil {
		return err
	}
	_, redacted, err := w.call("agent", "research_result", partial, nil)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(redacted)
	p("  research-only token: start with join %d; result carries post text: %v", join, strings.Contains(string(raw), `"excerpt"`))

	client := mcp.NewClient(&mcp.Implementation{Name: "demo", Version: "0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: base + "/mcp?tools=all", HTTPClient: &http.Client{Transport: inProcess{w.handler, "owner"}}, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return fmt.Errorf("mcp connect: %w", err)
	}
	defer func() { _ = session.Close() }()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		return err
	}
	var names []string
	for _, t := range tools.Tools {
		names = append(names, t.Name)
	}
	sort.Strings(names)
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "research_result", Arguments: map[string]any{"job_id": partial}})
	if err != nil {
		return err
	}
	var viaMCP struct {
		Findings []json.RawMessage `json:"findings"`
	}
	if raw, err := json.Marshal(res.StructuredContent); err == nil {
		_ = json.Unmarshal(raw, &viaMCP)
	}
	p("  MCP tools: %s", strings.Join(names, ", "))
	p("  same result over MCP: %d findings", len(viaMCP.Findings))
	return w.conversation(ctx)
}

// conversation shows the account working a bot's menu through the MCP
// tools, with a token that may talk to that one bot and do nothing else.
func (w *demoWorld) conversation(ctx context.Context) error {
	p := func(format string, args ...any) { fmt.Fprintf(w.out, format+"\n", args...) }
	client := mcp.NewClient(&mcp.Implementation{Name: "demo", Version: "0"}, nil)
	s, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: base + "/mcp?tools=all", HTTPClient: &http.Client{Transport: inProcess{w.handler, "talker"}}, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return fmt.Errorf("mcp connect: %w", err)
	}
	defer func() { _ = s.Close() }()
	tools, err := s.ListTools(ctx, nil)
	if err != nil {
		return err
	}
	var names []string
	for _, t := range tools.Tools {
		names = append(names, t.Name)
	}
	sort.Strings(names)
	p("\n== A conversation with a bot (account T1/U1 and the fixture's %s, over MCP)", botscript.Username)
	p("  tools of this token: %s", strings.Join(names, ", "))

	// call runs a tool and returns its result, or the error line of a
	// refused call.
	call := func(tool string, args map[string]any) (app.ActionResult, string, error) {
		if tool != "bot_read" && args["idempotency_key"] == nil {
			args["idempotency_key"] = rand.Text()
		}
		res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			return app.ActionResult{}, "", err
		}
		if res.IsError {
			line := ""
			for _, c := range res.Content {
				if t, ok := c.(*mcp.TextContent); ok {
					line += t.Text
				}
			}
			return app.ActionResult{}, line, nil
		}
		var out app.ActionResult
		raw, err := json.Marshal(res.StructuredContent)
		if err != nil {
			return out, "", err
		}
		return out, "", json.Unmarshal(raw, &out)
	}
	show := func(res app.ActionResult) {
		if res.Answer != nil && res.Answer.Text != "" {
			kind := "a notice"
			if res.Answer.Alert {
				kind = "an alert"
			}
			p("    the bot answers with %s %q", kind, res.Answer.Text)
		}
		for _, m := range res.Messages {
			p("    message %d: %s", m.ID, strings.ReplaceAll(m.Text, "\n", " / "))
			for _, row := range m.Buttons {
				var cells []string
				for _, b := range row {
					if b.Pressable {
						cells = append(cells, "["+b.Text+"]")
					} else {
						cells = append(cells, "("+b.Kind+") "+b.Text)
					}
				}
				p("      %s", strings.Join(cells, " "))
			}
			for _, row := range m.Keyboard {
				p("      keys: %s", strings.Join(row, ", "))
			}
		}
	}
	// button names a button of the last result by its text.
	button := func(res app.ActionResult, text string) map[string]any {
		for _, m := range res.Messages {
			for _, row := range m.Buttons {
				for _, b := range row {
					if b.Text == text {
						return map[string]any{"account": "U1", "bot": botscript.Username,
							"message_id": m.ID, "row": b.Row, "column": b.Column, "expect_text": text}
					}
				}
			}
		}
		return map[string]any{"account": "U1", "bot": botscript.Username, "message_id": 0, "expect_text": text}
	}
	chat := map[string]any{"account": "U1", "bot": botscript.Username}

	p("  bot_start")
	started, _, err := call("bot_start", chat)
	if err != nil {
		return err
	}
	show(started)
	p("  bot_press Plans")
	menu, _, err := call("bot_press", button(started, "Plans"))
	if err != nil {
		return err
	}
	show(menu)
	p("  bot_press 1 month")
	buy := button(menu, "1 month")
	buy["idempotency_key"] = "demo-order"
	order, _, err := call("bot_press", buy)
	if err != nil {
		return err
	}
	show(order)
	orders := w.eng.BotChat(engine.Account{Tenant: "T1", User: "U1"}).Orders
	p("  orders the bot took: %d", orders())

	p("  boundaries")
	_, line, err := call("bot_start", map[string]any{"account": "U1", "bot": "@other_bot"})
	if err != nil {
		return err
	}
	p("    a bot that is not on the list: %s", line)
	_, line, err = call("bot_press", button(started, "Website"))
	if err != nil {
		return err
	}
	p("    pressing the link button: %s", line)
	again, _, err := call("bot_press", buy)
	if err != nil {
		return err
	}
	repeated := "done again"
	if again.Repeated {
		repeated = "repeated"
	}
	p("    the same press again under one key: %s, orders still %d", repeated, orders())
	return nil
}

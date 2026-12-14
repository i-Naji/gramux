package app_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/audit"
	"github.com/i-Naji/gramux/internal/botstore"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/oauth"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/store/sqlite/sqlitetest"
	"github.com/i-Naji/gramux/internal/testkit"
)

// What was asked for before credentials were kept belongs to nobody after the
// upgrade: it is not carried out, and what was finished stays readable.
func TestWhatWasAskedBeforeAnUpgradeIsNotDoneAfterIt(t *testing.T) {
	// Today's service says what the rows of a request look like.
	now := newWorld(t)
	now.svc.Chats = now.eng
	done := now.start(owner, now.base())
	now.drain()
	var request, result string
	if err := now.db.QueryRow(`SELECT request, result FROM job WHERE id = ?`, done.ID).Scan(&request, &result); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "service.db")
	sqlitetest.Old{Version: 2, Features: sqlitetest.Features{Normal: true, Research: true, Mirror: true, Bots: true, Join: true}}.Write(t, path)
	old := sqlitetest.OpenFile(t, path)
	at := now.f.Now.Unix()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO approval (id, tenant, account, caller, action, chat, payload, payload_hash, grant_json, nonce, state, created, expires, card_account, card_chat, card_msg)
			VALUES ('aa', 'T1', 'U1', 'sender', 'send', 'user:502', '{"text":"hi"}', 'h', '{"Name":"sender","Tenant":"T1"}', 'n', 'pending', ?, ?, 'cards', 'user:42', 9)`, []any{at, at + 3600}},
		{`INSERT INTO approval (id, tenant, account, caller, action, chat, payload_hash, nonce, state, result, created, expires)
			VALUES ('bb', 'T1', 'U1', 'sender', 'send', 'user:502', 'h', 'n', 'approved', '{"message_id":7}', ?, ?)`, []any{at, at + 3600}},
		{`INSERT INTO bot_owner (tenant, account, owner_id, paired_at) VALUES ('T1', 'cards', 42, 1)`, nil},
		{`INSERT INTO job (id, tenant, account, caller, idem_key, request_hash, request, state, phase, created_at, deadline_at, next_run_at)
			VALUES ('cc', 'T1', 'U1', 'owner', 'k1', 'h', ?, 'queued', '', ?, ?, ?)`, []any{request, at, at + 3600, at}},
		{`INSERT INTO job (id, tenant, account, caller, idem_key, request_hash, request, state, phase, created_at, deadline_at, next_run_at, finished_at, result, delivery)
			VALUES ('dd', 'T1', 'U1', 'owner', 'k2', 'h', ?, 'done', 'deliver', ?, ?, ?, ?, ?, 'sent')`, []any{request, at, at + 3600, at, at, result}},
		{`INSERT INTO oauth_client VALUES ('client', 'claude.ai', '["https://claude.ai/cb"]', ?)`, []any{at}},
		{`INSERT INTO oauth_token (hash, kind, client, access, expires, revoked) VALUES ('t1', 'access', 'client', 'sender', ?, 0), ('t2', 'refresh', 'client', 'sender', ?, 0)`,
			[]any{at + 3600, at + 3600}},
	} {
		if _, err := old.Exec(q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := sqlite.Migrate(ctx, path); err != nil {
		t.Fatal(err)
	}

	w := worldAt(t, path)
	f := &fakeBotWriter{}
	w.svc.Chats, w.svc.Audit = w.eng, audit.New(w.db, w.clk.Now)
	w.svc.Approvals, w.svc.ApprovalBots = approval.New(w.db, w.clk.Now), map[string]engine.Account{"T1": cardBot}
	w.svc.BotWriter, w.svc.BotStore = f, botstore.New(w.db, w.clk.Now)
	// The accesses are those of before, with their names and permissions.
	asSender, asOwner := w.as(sender), w.as(owner)

	w.svc.HandlePress(ctx, cardBot, botstore.Press{Chat: "user:42", FromID: "user:42", Data: "apv:y:aa:n"})
	if r, err := w.svc.Approvals.Get(ctx, "aa"); err != nil || r.State != approval.Failed || r.Reason != "access_ended" || w.eng.SentTo("user:502") != 0 {
		t.Errorf("the pending approval: %+v %v", r, err)
	}
	if !strings.Contains(f.editText, "before an upgrade") {
		t.Errorf("its card: %q", f.editText)
	}
	// Nobody's approvals are not read by whoever has the name now.
	for _, id := range []string{"aa", "bb"} {
		if _, err := w.svc.ApprovalStatus(asSender, sender, id, 0); !errors.Is(err, app.ErrNotFound) {
			t.Errorf("approval %s: %v", id, err)
		}
	}
	if r, err := w.svc.Approvals.Get(ctx, "bb"); err != nil || !strings.Contains(r.Result, "7") {
		t.Errorf("the finished approval: %+v %v", r, err)
	}

	w.drain()
	if j, err := w.svc.Status(asOwner, owner, "cc"); err != nil || j.State != jobs.Failed || !strings.Contains(j.Reason, "before an upgrade") {
		t.Errorf("the unfinished job: %+v %v", j, err)
	}
	if calls := w.eng.CallCounts(); len(calls) != 0 {
		t.Errorf("Telegram was asked for %v", calls)
	}
	if r, err := w.svc.Result(asOwner, owner, "dd"); err != nil || len(r.Findings) == 0 {
		t.Errorf("the finished job's result: %+v %v", r, err)
	}

	clients := &oauth.Server{DB: w.db, Now: testkit.NewClock().Now, Accesses: func() []policy.Principal { return nil }}
	if list, err := clients.Clients(ctx); err != nil || len(list) == 0 {
		t.Errorf("the clients: %+v %v", list, err)
	}
	var live int
	if err := w.db.QueryRow(`SELECT count(*) FROM oauth_token WHERE revoked = 0`).Scan(&live); err != nil || live != 0 {
		t.Errorf("%d tokens from before still work, %v", live, err)
	}
}

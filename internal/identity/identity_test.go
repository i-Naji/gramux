package identity_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/identity"
	"github.com/i-Naji/gramux/internal/store/sqlite"
	"github.com/i-Naji/gramux/internal/testkit"
)

var (
	ctx = context.Background()
	at  = time.Unix(1000, 0)
	u1  = engine.Account{Tenant: "T", User: "U1"}
	u2  = engine.Account{Tenant: "T", User: "U2"}
)

func TestAnAccountStaysTheUserItFirstWas(t *testing.T) {
	s := identity.New(testkit.DB(t))
	if _, known, err := s.Get(ctx, u1); known || err != nil {
		t.Fatalf("before it ever connected: %v %v", known, err)
	}
	for i := range 2 {
		if err := s.Settle(ctx, u1, 501, identity.User, at.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatalf("connection %d: %v", i+1, err)
		}
	}
	var other *engine.OtherUser
	if err := s.Settle(ctx, u1, 502, identity.User, at.Add(5*time.Hour)); !errors.As(err, &other) || other.Was != 501 || other.Is != 502 ||
		!errors.Is(err, engine.ErrNotAuthorized) || !strings.Contains(err.Error(), "gramux import --force --account U1 --tenant T") {
		t.Errorf("another user: %v", err)
	}
	got, known, err := s.Get(ctx, u1)
	if err != nil || !known || got.ID != 501 || got.Kind != identity.User || !got.Seen.Equal(at.Add(time.Hour)) {
		t.Errorf("identity: %+v %v %v", got, known, err)
	}
	if err := s.Settle(ctx, u2, 502, identity.Bot, at); err != nil {
		t.Errorf("the other account: %v", err)
	}
}

// What is kept of an account when its name is given to another user: the
// journal, the audit log and what counts against the caps are history, and
// decided approvals belong to it.
var history = []string{"audit", "bot_action", "action_part", "cap_use", "cap_recipient", "approval"}

// Tables that hold nothing of an account.
var notOfAccounts = []string{"oauth_client", "oauth_request", "oauth_choice", "oauth_token", "upkeep"}

// fill puts a row of an account, Telegram user and tenant in every table.
// Anything else in it is the same for all, but the ids.
func fill(t *testing.T, db *sqlite.DB, a engine.Account, user int) {
	t.Helper()
	for _, table := range tables(t, db) {
		rows, err := db.Query(`SELECT name, type FROM pragma_table_info(?) ORDER BY cid`, table)
		if err != nil {
			t.Fatal(err)
		}
		var values []string
		for rows.Next() {
			var name, typ string
			if err := rows.Scan(&name, &typ); err != nil {
				t.Fatal(err)
			}
			v := fmt.Sprint(user)
			switch {
			case name == "tenant":
				v = "'" + a.Tenant + "'"
			case name == "account":
				v = "'" + a.User + "'"
			case name == "state" && table == "approval":
				v = "'pending'"
			case typ == "TEXT":
				v = "'" + name + a.User + "'"
			}
			values = append(values, v)
		}
		rows.Close()
		if _, err := db.Exec(`INSERT INTO ` + table + ` VALUES (` + strings.Join(values, ",") + `)`); err != nil {
			t.Fatalf("fill %s: %v", table, err)
		}
	}
	// A job's rows go by its id.
	for _, q := range []string{`UPDATE job_source SET job_id = ? WHERE job_id = ?`, `UPDATE job_record SET job_id = ? WHERE job_id = ?`} {
		if _, err := db.Exec(q, "id"+a.User, "job_id"+a.User); err != nil {
			t.Fatal(err)
		}
	}
}

func tables(t *testing.T, db *sqlite.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT IN ('chat_counts', 'sqlite_sequence') ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func rowsOf(t *testing.T, db *sqlite.DB, table string) (n int) {
	t.Helper()
	if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A table added later fails here until Forget clears it or it is listed as
// kept.
func TestForgettingAnAccountClearsAllButItsHistory(t *testing.T) {
	db := testkit.DB(t)
	fill(t, db, u1, 501)
	fill(t, db, u2, 502)
	cleared, err := identity.New(db).Forget(ctx, u1, false, at)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Approvals != 1 || cleared.Jobs != 1 {
		t.Errorf("cleared %+v", cleared)
	}
	for _, table := range tables(t, db) {
		want := 1
		if slices.Contains(history, table) || slices.Contains(notOfAccounts, table) || table == "owner_status" {
			want = 2 // owner_status goes with a bot, below
		}
		if n := rowsOf(t, db, table); n != want {
			t.Errorf("%s has %d rows, want %d", table, n, want)
		}
	}
	if n := rowsOf(t, db, "chat_counts WHERE user_id = 501"); n != 0 {
		t.Error("the totals of its chats are still there")
	}
	var state, reason, payload string
	if err := db.QueryRow(`SELECT state, reason, payload FROM approval WHERE account = 'U1'`).Scan(&state, &reason, &payload); err != nil ||
		state != "failed" || reason != "account_replaced" || payload != "" {
		t.Errorf("its pending approval: %s %s %q %v", state, reason, payload, err)
	}
	if err := db.QueryRow(`SELECT state FROM approval WHERE account = 'U2'`).Scan(&state); err != nil || state != "pending" {
		t.Errorf("the other account's approval: %s %v", state, err)
	}
	// The name is free now.
	if err := identity.New(db).Settle(ctx, u1, 777, identity.User, at); err != nil {
		t.Errorf("the new user: %v", err)
	}
}

// Two accounts can be one Telegram user. What is known of that user stays
// for the other one.
func TestForgettingOneOfTwoNamesKeepsTheUsersCaches(t *testing.T) {
	db := testkit.DB(t)
	s := identity.New(db)
	for _, a := range []engine.Account{u1, u2} {
		if err := s.Settle(ctx, a, 501, identity.User, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO access_hash VALUES (501, 'user', 2, 3)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Forget(ctx, u1, false, at); err != nil || rowsOf(t, db, "access_hash") != 1 {
		t.Errorf("forgetting one name: %v, %d hashes", err, rowsOf(t, db, "access_hash"))
	}
	if _, err := s.Forget(ctx, u2, false, at); err != nil || rowsOf(t, db, "access_hash") != 0 {
		t.Errorf("forgetting both: %v, %d hashes", err, rowsOf(t, db, "access_hash"))
	}
}

// Cards that a bot sent cannot be answered or updated by another bot.
func TestForgettingABotEndsTheApprovalsOnItsCards(t *testing.T) {
	db := testkit.DB(t)
	s := identity.New(db)
	bot := engine.Account{Tenant: "T", User: "cards"}
	if err := s.Settle(ctx, bot, 900, identity.Bot, at); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO approval (id, tenant, account, caller, action, chat, payload_hash, nonce, state, created, expires, card_account) VALUES
			('on-its-card', 'T', 'U1', 'a', 'send', 'user:1', 'h', 'n', 'pending', 1, 2, 'cards'),
			('being-done', 'T', 'U1', 'a', 'send', 'user:1', 'h', 'n', 'approved', 1, 2, 'cards'),
			('elsewhere', 'T2', 'U1', 'a', 'send', 'user:1', 'h', 'n', 'pending', 1, 2, 'cards')`,
		`INSERT INTO owner_status (tenant, caller, key, message_id, updated) VALUES ('T', 'a', 'k', 5, 1), ('T2', 'a', 'k', 5, 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if cleared, err := s.Forget(ctx, bot, false, at); err != nil || cleared.Approvals != 2 || !cleared.Known {
		t.Errorf("cleared %+v %v", cleared, err)
	}
	if n := rowsOf(t, db, "owner_status"); n != 1 {
		t.Errorf("%d status messages, want that of the other tenant", n)
	}
}

// Right after the upgrade nobody knows who an account was. What goes by its
// name is cleared, and what goes by the Telegram user is not.
func TestForgettingAnAccountThatWasNeverSeen(t *testing.T) {
	db := testkit.DB(t)
	bot := engine.Account{Tenant: "T", User: "cards"}
	for _, q := range []string{
		`INSERT INTO owner_status (tenant, caller, key, message_id, updated) VALUES ('T', 'a', 'k', 5, 1)`,
		`INSERT INTO access_hash VALUES (501, 'user', 2, 3)`,
		`INSERT INTO outbox (tenant, account, key, random_id, text, state) VALUES ('T', 'U1', 'k', 1, 'x', 'sent')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s := identity.New(db)
	if cleared, err := s.Forget(ctx, u1, false, at); err != nil || cleared.Known || rowsOf(t, db, "outbox") != 0 || rowsOf(t, db, "access_hash") != 1 || rowsOf(t, db, "owner_status") != 1 {
		t.Errorf("a person: %+v %v", cleared, err)
	}
	// The configuration says that this one is a bot.
	if cleared, err := s.Forget(ctx, bot, true, at); err != nil || cleared.Known || rowsOf(t, db, "owner_status") != 0 {
		t.Errorf("a bot: %+v %v, %d status messages", cleared, err, rowsOf(t, db, "owner_status"))
	}
}

// What the old user began is neither finished nor repeated by the new one.
func TestForgettingAnAccountEndsItsOpenWrites(t *testing.T) {
	db := testkit.DB(t)
	if _, err := db.Exec(`INSERT INTO bot_action (id, tenant, account, caller, idem_key, kind, bot, request_hash, random_id, state, created_at, attempted_at) VALUES
			('begun', 'T', 'A', 'c', 'k1', 'message', 'user:1', 'h', 1, 'reserved', 1, 1), ('planned', 'T', 'A', 'c', 'k2', 'message', 'user:1', 'h', 2, 'reserved', 1, 0), ('other', 'T', 'B', 'c', 'k1', 'message', 'user:1', 'h', 3, 'reserved', 1, 1);
		INSERT INTO action_part (action_id, idx, body, state) VALUES ('begun', 0, 'x', 'sent'), ('begun', 1, 'x', 'planned'), ('planned', 0, 'x', 'planned'), ('other', 0, 'x', 'planned')`); err != nil {
		t.Fatal(err)
	}
	if _, err := identity.New(db).Forget(t.Context(), engine.Account{Tenant: "T", User: "A"}, false, time.Unix(9, 0)); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{
		`SELECT group_concat(id || ':' || state, ' ') FROM (SELECT * FROM bot_action ORDER BY id)`:                    "begun:uncertain other:reserved planned:reserved",
		`SELECT group_concat(action_id || ':' || body, ' ') FROM (SELECT * FROM action_part ORDER BY action_id, idx)`: "begun: begun: other:x",
	} {
		var got string
		if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Errorf("%q %v, want %q", got, err, want)
		}
	}
}

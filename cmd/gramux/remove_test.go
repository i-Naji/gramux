package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/store/sqlite/sqlitetest"
	"github.com/i-Naji/gramux/internal/testkit"
)

func removalWorld(t *testing.T, edit func(*config.Config)) *world {
	t.Helper()
	w := newWorld(t)
	cfg := &config.Config{
		Engine: "gotd", Database: "service.db", Sessions: "sessions", Listen: "127.0.0.1:0",
		AccountList: []config.Account{{Tenant: "T", ID: "first"}, {Tenant: "T", ID: "other"}},
		Tokens: []config.Token{
			{Tenant: "T", Name: "one", SHA256: config.Hash("one"), Accounts: []string{"first"}, Scopes: []string{"chats"}},
			{Tenant: "T", Name: "both", SHA256: config.Hash("both"), Accounts: []string{"first", "other"}, Scopes: []string{"chats"}},
		},
	}
	if edit != nil {
		edit(cfg)
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(w.cfg), 0700)
	os.WriteFile(w.cfg, data, 0600)
	w.load()
	return w
}

func seedRemoval(t *testing.T, w *world, same bool) (gone, kept []string) {
	t.Helper()
	cfg := w.load()
	db := testkit.DBAt(t, cfg.Database)
	other := 502
	if same {
		other = 501
	}
	for _, q := range []string{
		fmt.Sprintf(`INSERT INTO account_identity VALUES ('T','first',501,'user',1),('T','other',%d,'user',1)`, other),
		`INSERT INTO chat (user_id,ns,peer_id,kind,title) VALUES (501,'user',1,'user','First'),(502,'user',2,'user','Other')`,
		`INSERT INTO approval (id,tenant,account,caller,action,chat,payload_hash,nonce,state,created,expires) VALUES
		('aaaaaaaaaa','T','first','c','send','user:1','h','n','pending',1,2),('bbbbbbbbbb','T','other','c','send','user:2','i','m','pending',1,2)`,
		`INSERT INTO job (id,tenant,account,caller,idem_key,request_hash,request,state,created_at,deadline_at,next_run_at) VALUES
		('j','T','first','c','k','h','{}','waiting',1,2,3), ('l','T','other','c','m','h','{}','waiting',1,2,3)`,
		`INSERT INTO audit (at,tenant,account,caller,action,outcome) VALUES (1,'T','first','c','send','ok')`,
		`INSERT INTO bot_action (id,tenant,account,caller,idem_key,kind,bot,request_hash,random_id,state,created_at) VALUES ('s','T','first','c','k','message','user:1','h',1,'done',1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	session := sessionFile(cfg, accountOf("T", "first"))
	gone = []string{
		filepath.Join(cfg.Files, "T", "first", "managed", "download"),
		filepath.Join(cfg.Files, ".staging", "aaaaaaaaaa", "copy"),
		session, session + ".imported", w.tokenFile("one"), session + ".own",
	}
	kept = []string{
		filepath.Join(cfg.Files, "T", "first", "owner", "original"),
		filepath.Join(cfg.Files, "T", "other", "managed", "download"),
		filepath.Join(cfg.Files, ".staging", "bbbbbbbbbb", "copy"),
		session + ".old-yesterday", sessionFile(cfg, accountOf("T", "other")), w.tokenFile("both"),
	}
	for _, path := range slices.Concat(gone, kept) {
		os.MkdirAll(filepath.Dir(path), 0700)
		os.WriteFile(path, []byte(path), 0600)
	}
	return gone, kept
}

func TestAccountRemove(t *testing.T) {
	for _, stop := range []string{"none", "database", "managed", "files", "session", "tokens", "same user"} {
		t.Run(stop, func(t *testing.T) {
			w := removalWorld(t, nil)
			original := fileText(t, w.cfg)
			gone, kept := seedRemoval(t, w, stop == "same user")
			args := []string{"account", "remove", "first", "--config", w.cfg, "--yes"}
			// Block just the next step. A retry sees the previous steps already done.
			block := map[string]string{
				"database": filepath.Dir(gone[0]), "managed": filepath.Dir(gone[1]),
				"files": gone[2], "session": gone[4],
				"tokens": filepath.Join(filepath.Dir(w.cfg), ".gramux.lock"),
			}[stop]
			if block != "" {
				os.Rename(block, block+".saved")
				if stop == "database" || stop == "managed" {
					os.Symlink(filepath.Dir(kept[0]), block)
				} else {
					os.MkdirAll(block, 0700)
					os.WriteFile(filepath.Join(block, "block"), nil, 0600)
				}
				if _, err := w.run(args...); err == nil || fileText(t, w.cfg) != original {
					t.Fatalf("stop after %s: %v", stop, err)
				}
				steps := map[string]int{"database": 0, "managed": 1, "files": 2, "session": 4, "tokens": 5}
				for _, path := range gone[:steps[stop]] {
					if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("stop after %s left %s", stop, path)
					}
				}
				os.RemoveAll(block)
				os.Rename(block+".saved", block)
			}
			out := w.must(args...)
			contains(t, out, "gramux compact", "Settings, Devices", filepath.Dir(kept[0]), "journal of sends", "audit log")
			if block != "" {
				contains(t, out, "not on record", "chat list")
			}
			for _, p := range gone {
				if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("still there: %s (%v)", p, err)
				}
			}
			for _, p := range kept {
				if fileText(t, p) != p {
					t.Errorf("changed %s", p)
				}
			}
			cfg := w.load()
			if len(cfg.AccountList) != 1 || cfg.AccountList[0].ID != "other" || len(cfg.Tokens) != 1 || cfg.Tokens[0].Name != "both" || !slices.Equal(cfg.Tokens[0].Accounts, []string{"other"}) {
				t.Fatal("wrong accounts or accesses left")
			}
			if b := backups(t, w.cfg); len(b) != 1 || fileText(t, b[0]) != original {
				t.Fatal("missing original configuration")
			}
			db := sqlitetest.OpenFile(t, cfg.Database)
			first := 0
			if stop == "same user" {
				first = 1
			}
			for table, want := range map[string]int{
				"chat WHERE title='First'": first, "chat WHERE title='Other'": 1,
				"account_identity": 1, "account_identity WHERE account='other'": 1,
				"job": 1, "job WHERE account='other'": 1,
				"approval WHERE account='first' AND state='failed'":  1,
				"approval WHERE account='other' AND state='pending'": 1,
				"audit": 1, "bot_action": 1,
			} {
				var n int
				if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != want {
					t.Errorf("%s: got %d want %d (%v)", table, n, want, err)
				}
			}
		})
	}
}

func TestAccountRemovePreview(t *testing.T) {
	w := removalWorld(t, nil)
	contains(t, w.must("help"), "account list|add|remove", "compact")
	contains(t, w.must("help", "account"), "--dry-run", "--yes", "--tenant")
	contains(t, w.must("help", "compact"), "Stop the service")
	seedRemoval(t, w, false)
	snapshot := func() map[string]string {
		files := map[string]string{}
		err := filepath.WalkDir(w.home, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			files[p] = "dir"
			if !d.IsDir() {
				info, err := d.Info()
				if err != nil {
					return err
				}
				files[p] = info.ModTime().String() + fileText(t, p)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	os.WriteFile(w.load().Database+".lock", []byte("stale"), 0600)
	before := snapshot()
	args := []string{"account", "remove", "first", "--config", w.cfg}
	contains(t, w.must(append(args, "--dry-run", "--yes")...), "T/first", "managed", "owner", "one.token")
	if _, err := w.run(args...); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatal(err)
	}
	c, _ := w.cli("no\n", true)
	if err := c.run(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, snapshot()) {
		t.Fatal("preview changed files")
	}
}

func TestAccountRemoveRefusals(t *testing.T) {
	bot := config.Account{Tenant: "T", ID: "helper", Kind: "bot", BotToken: "helper.key"}
	for _, tc := range []struct {
		id, want string
		edit     func(*config.Config)
	}{
		{"missing", "not configured", nil},
		{"first", "--tenant", func(c *config.Config) {
			c.AccountList = append(c.AccountList, config.Account{Tenant: "U", ID: "first"})
		}},
		{"first", "only account", func(c *config.Config) { c.AccountList = c.AccountList[:1]; c.Tokens = nil }},
		{"helper", "owner_bot", func(c *config.Config) {
			c.AccountList = append(c.AccountList, bot)
			c.OwnerBots = config.TenantBots{"": "helper"}
		}},
		{"helper", "approvals.bot", func(c *config.Config) {
			c.AccountList = append(c.AccountList, bot)
			c.Approvals = &config.Approvals{Bot: config.TenantBots{"T": "T/helper"}}
		}},
		{"first", "alerts", func(c *config.Config) {
			c.AccountList = append(c.AccountList, bot)
			c.OwnerBots = config.TenantBots{"": "helper"}
			c.Alerts = []config.Alert{{Name: "watch", Account: "T/first", Chats: []string{"*"}}}
		}},
		{"first", "webhooks", func(c *config.Config) {
			c.Webhooks = []config.Webhook{{Name: "watch", URL: "https://example.org", SecretFile: "unused", Account: "first", Chats: []string{"*"}}}
		}},
	} {
		t.Run(tc.want, func(t *testing.T) {
			w := removalWorld(t, tc.edit)
			before := fileText(t, w.cfg)
			_, err := w.run("account", "remove", tc.id, "--yes", "--config", w.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) || fileText(t, w.cfg) != before {
				t.Fatalf("expected %s: %v", tc.want, err)
			}
		})
	}
}

func TestAccountRemoveAndCompactOffline(t *testing.T) {
	for _, kind := range []string{"database", "session"} {
		t.Run(kind, func(t *testing.T) {
			w := removalWorld(t, nil)
			cfg := w.load()
			seedRemoval(t, w, false)
			var release func()
			var err error
			if kind == "database" {
				release, err = lockDatabase(cfg)
			} else {
				release, err = lockSessions(cfg, accountOf("T", "first"))
			}
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			for _, args := range [][]string{{"account", "remove", "first", "--yes"}, {"account", "remove", "first", "--dry-run"}, {"compact"}} {
				if _, err := w.run(append(args, "--config", w.cfg)...); err == nil || !strings.Contains(err.Error(), "in use") {
					t.Fatalf("%v: %v", args, err)
				}
			}
		})
	}
}

func TestAccountRemoveTenantAndBot(t *testing.T) {
	w := removalWorld(t, func(cfg *config.Config) {
		cfg.AccountList = append(cfg.AccountList, config.Account{Tenant: "U", ID: "first"}, config.Account{Tenant: "T", ID: "helper", Kind: "bot", BotToken: "helper.key"})
		cfg.Tokens = append(cfg.Tokens, config.Token{Tenant: "U", Name: "one", Accounts: []string{"first"}, SHA256: config.Hash("untouched"), Scopes: []string{"chats"}})
		cfg.Tokens[1].Bots = []string{"@helper"}
		cfg.Tokens[1].Scopes = append(cfg.Tokens[1].Scopes, "interact")
		cfg.OwnerBots = config.TenantBots{"T": "helper"}
		cfg.Approvals = &config.Approvals{Elicit: config.Elicit{"T/one", "both"}}
		cfg.OAuth = &config.OAuth{Issuer: "https://example.org", Accesses: []string{"T/one"}}
	})
	os.MkdirAll(filepath.Dir(w.tokenFile("one")), 0700)
	os.WriteFile(w.tokenFile("one"), []byte("untouched"), 0600)
	out := w.must("account", "remove", "first", "--tenant", "T", "--yes", "--config", w.cfg)
	contains(t, out, "Disable OAuth", "Keep shared token")
	cfg := w.load()
	if cfg.OAuth != nil || !slices.Equal(cfg.Approvals.Elicit, []string{"both"}) || fileText(t, w.tokenFile("one")) != "untouched" || cfg.AccountList[1].Tenant != "U" || cfg.Tokens[1].Tenant != "U" {
		t.Fatal("wrong tenant or access list")
	}
	cfg.OwnerBots = nil
	raw, _ := json.Marshal(cfg)
	os.WriteFile(w.cfg, raw, 0600)
	key := cfg.AccountList[2].BotToken
	os.WriteFile(key, []byte("bot"), 0600)
	out = w.must("account", "remove", "helper", "--yes", "--config", w.cfg)
	contains(t, out, key, "@BotFather")
	if fileText(t, key) != "bot" || len(w.token("both").Bots) != 0 || !slices.Equal(w.token("both").Scopes, []string{"chats"}) {
		t.Fatal("bot token or access")
	}
}

func TestAccountRemoveInPlace(t *testing.T) {
	for _, source := range []*config.SessionSource{{StringFile: "external"}, {TData: "desktop", PasscodeFile: "passcode"}} {
		w := removalWorld(t, func(cfg *config.Config) { cfg.AccountList[0].Session = source })
		path := filepath.Join(filepath.Dir(w.cfg), "external")
		if source.TData != "" {
			path = filepath.Join(filepath.Dir(w.cfg), "desktop", "key")
		}
		os.MkdirAll(filepath.Dir(path), 0700)
		os.WriteFile(path, []byte("kept"), 0600)
		db := testkit.DBAt(t, w.load().Database)
		db.Close()
		out := w.must("account", "remove", "first", "--yes", "--config", w.cfg)
		contains(t, out, "not on record", "chat list", source.TData+source.StringFile)
		if fileText(t, path) != "kept" {
			t.Fatal("lost external authorization")
		}
	}
}

func TestAccountRemoveProtectsAuthorization(t *testing.T) {
	w := removalWorld(t, func(cfg *config.Config) {
		cfg.AccountList[0].Session = &config.SessionSource{StringFile: "sessions/T/first.session"}
	})
	gone, _ := seedRemoval(t, w, false)
	if _, err := w.run("account", "remove", "first", "--yes", "--config", w.cfg); err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Fatal(err)
	}
	for _, p := range gone {
		if fileText(t, p) != p {
			t.Fatalf("changed %s", p)
		}
	}
}

func TestAccountRemoveSessionLink(t *testing.T) {
	w := removalWorld(t, nil)
	gone, kept := seedRemoval(t, w, false)
	os.Remove(gone[2])
	if err := os.Symlink(kept[0], gone[2]); err != nil {
		t.Fatal(err)
	}
	if _, err := w.run("account", "remove", "first", "--yes", "--config", w.cfg); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatal(err)
	}
	if _, err := os.Stat(kept[0] + ".lock"); !errors.Is(err, os.ErrNotExist) || fileText(t, kept[0]) != kept[0] {
		t.Fatal("followed the session link")
	}
}

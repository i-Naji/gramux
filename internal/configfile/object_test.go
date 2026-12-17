package configfile

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/private/privatetest"
)

func TestObjectKeepsOrderAndUntouchedValues(t *testing.T) {
	raw := `{"zeta": 1, "alpha": {"keep": [1,2,3]}, "num": 1.50}`
	o, err := ParseObject([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Set("alpha2", "x"); err != nil {
		t.Fatal(err)
	}
	out, _ := o.MarshalJSON()
	if string(out) != `{"zeta":1,"alpha":{"keep": [1,2,3]},"num":1.50,"alpha2":"x"}` {
		t.Errorf("got %s", out)
	}
}

func TestParseObjectRejectsWhatIsNotOneObject(t *testing.T) {
	for _, raw := range []string{``, `[]`, `{} {}`, `{} x`, `{"a":1}garbage`, `{"a":1,"a":2}`, `{"a":}`, "// c\n{}"} {
		if _, err := ParseObject([]byte(raw)); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestDocEditsKeepRelativePathsAndUnrelatedEntries(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "with space")
	os.MkdirAll(dir, 0o755)
	path := filepath.Join(dir, "config.json")
	token, hash, _ := config.NewToken()
	_ = token
	orig := `{
  "listen": "127.0.0.1:8787",
  "database": "data/service.db",
  "engine": "fixture",
  "retention": {"actions_days": 7},
  "accounts": [{"tenant": "T1", "id": "U1"}],
  "tokens": [{"name": "news", "sha256": "` + hash + `", "tenant": "T1", "accounts": ["U1"], "scopes": ["research"], "sources": ["@a_channel"]}]
}`
	os.WriteFile(path, []byte(orig), 0o640)
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if changed, _ := d.Changed(); changed {
		t.Error("opened document reports a change")
	}
	if b, _ := d.Bytes(); string(b) != orig {
		t.Error("unchanged bytes differ")
	}
	if err := d.AddAccount(config.Account{Tenant: "T1", ID: "U2"}); err != nil {
		t.Fatal(err)
	}
	if err := d.AddAccount(config.Account{Tenant: "T1", ID: "U2"}); err == nil {
		t.Error("added an account twice")
	}
	ch := &Change{Doc: d}
	h2, tf, err := ch.NewToken("reader", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.PutToken(config.Token{Name: "reader", SHA256: h2, Tenant: "T1", Accounts: []string{"U2"}, Scopes: []string{"chats"}}); err != nil {
		t.Fatal(err)
	}
	res, err := ch.Commit()
	if err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	for _, want := range []string{`"database": "data/service.db"`, `"actions_days": 7`, `"name": "news"`, `"sources": [`} {
		if !strings.Contains(string(after), want) {
			t.Errorf("lost %s:\n%s", want, after)
		}
	}
	if strings.Index(string(after), `"listen"`) > strings.Index(string(after), `"tokens"`) {
		t.Error("member order changed")
	}
	if strings.Contains(string(after), dir) {
		t.Error("resolved paths were written")
	}
	if res.Backup == "" {
		t.Fatal("no backup")
	}
	if b, _ := os.ReadFile(res.Backup); string(b) != orig {
		t.Error("backup differs from the original")
	}
	privatetest.Want(t, tf)
	// The user's directory keeps its permissions.
	if fi, _ := os.Stat(dir); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o755 {
		t.Errorf("config directory changed to %o", fi.Mode().Perm())
	}
}

func TestWritesRefuseSymlinksAndUnsafeNames(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	os.WriteFile(target, []byte("keep"), 0o600)
	link := filepath.Join(dir, "config.json")
	os.Symlink(target, link)
	if err := WriteAtomic(link, []byte("x"), 0o600); err == nil {
		t.Error("wrote through a symlink")
	}
	if _, err := Open(link); err == nil {
		t.Error("opened a symlinked configuration for editing")
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Error("target changed")
	}
	for _, name := range []string{"../x", "a/b", "", ".", "x y", strings.Repeat("a", 65)} {
		if _, err := TokenPath(filepath.Join(dir, "c.json"), name); err == nil {
			t.Errorf("token name %q accepted", name)
		}
	}
	// A token file that is a symlink, or readable by others, is refused.
	tokens := filepath.Join(dir, "tokens")
	os.MkdirAll(tokens, 0o700)
	os.Symlink(target, filepath.Join(tokens, "evil.token"))
	if _, err := ReadToken(filepath.Join(tokens, "evil.token")); err == nil {
		t.Error("read a symlinked token")
	}
	open := filepath.Join(tokens, "open.token")
	os.WriteFile(open, []byte("gmx_x"), 0o600)
	privatetest.Share(t, open)
	if _, err := ReadToken(open); err == nil {
		t.Error("read a token others can read")
	}
}

func TestDefaultPathHonoursEnvironment(t *testing.T) {
	root := t.TempDir() // absolute on every system
	in := func(names ...string) string { return filepath.Join(append([]string{root}, names...)...) }
	env := map[string]string{"HOME": in("h")}
	get := func(k string) string { return env[k] }
	if p, _ := DefaultPath(get); p != in("h", ".config", "gramux", "config.json") {
		t.Errorf("home: %s", p)
	}
	env["XDG_CONFIG_HOME"] = in("x")
	if p, _ := DefaultPath(get); p != in("x", "gramux", "config.json") {
		t.Errorf("xdg: %s", p)
	}
	env["XDG_CONFIG_HOME"] = "relative"
	if p, _ := DefaultPath(get); p != in("h", ".config", "gramux", "config.json") {
		t.Errorf("relative xdg used: %s", p)
	}
	env[EnvConfig] = in("elsewhere", "c.json")
	if p, _ := DefaultPath(get); p != in("elsewhere", "c.json") {
		t.Errorf("GRAMUX_CONFIG: %s", p)
	}
}

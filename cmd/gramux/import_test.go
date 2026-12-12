package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gotd/td/session"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/engine"
)

// telethonString builds a session string as Telethon writes one: version
// "1", then base64url of DC, IPv4 address, port and the 256-byte key.
func telethonString(t *testing.T, key byte) string {
	t.Helper()
	var b bytes.Buffer
	b.WriteByte(2)
	b.Write([]byte{149, 154, 167, 51})
	_ = binary.Write(&b, binary.BigEndian, uint16(443))
	b.Write(bytes.Repeat([]byte{key}, 256))
	return "1" + base64.URLEncoding.EncodeToString(b.Bytes())
}

func secretFile(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "session.txt")
	if err := os.WriteFile(p, []byte(text+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestASessionStringIsImportedForAnAccount(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd)
	str := telethonString(t, 7)
	var out bytes.Buffer
	err := run(context.Background(), []string{"import", "--config", path, "--account", "U1", "--session-file", secretFile(t, str)}, &out, func(string) string { return "" })
	if err != nil {
		t.Fatalf("import: %v\n%s", err, out.String())
	}
	loaded, loadErr := config.Load(path)
	if loadErr != nil || !loaded.Light()[engine.Account{Tenant: "T1", User: "U1"}] {
		t.Fatalf("import did not default to light: %v", loadErr)
	}
	file := filepath.Join(filepath.Dir(path), "sessions", "T1", "U1.session")
	info, err := os.Stat(file)
	if err != nil {
		t.Fatalf("no session file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the session file has mode %v", info.Mode().Perm())
	}
	data, err := (&session.Loader{Storage: &session.FileStorage{Path: file}}).Load(context.Background())
	if err != nil {
		t.Fatalf("the written session does not load: %v", err)
	}
	if data.DC != 2 || !bytes.Equal(data.AuthKey, bytes.Repeat([]byte{7}, 256)) {
		t.Errorf("imported DC %d, key %x...", data.DC, data.AuthKey[:4])
	}
	// The credential is never printed.
	if strings.Contains(out.String(), str[1:20]) || !strings.Contains(out.String(), "DC 2") {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestAnImportDoesNotReplaceASessionUnlessAsked(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd)
	env := func(string) string { return "" }
	first := []string{"import", "--config", path, "--account", "U1", "--session-file", secretFile(t, telethonString(t, 1))}
	if err := run(context.Background(), first, &bytes.Buffer{}, env); err != nil {
		t.Fatal(err)
	}
	second := []string{"import", "--config", path, "--account", "U1", "--session-file", secretFile(t, telethonString(t, 2))}
	if err := run(context.Background(), second, &bytes.Buffer{}, env); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Errorf("a second import replaced the session: %v", err)
	}
	loaded, loadErr := config.Load(path)
	if loadErr != nil || !loaded.Light()[engine.Account{Tenant: "T1", User: "U1"}] {
		t.Fatalf("import did not default to light: %v", loadErr)
	}
	file := filepath.Join(filepath.Dir(path), "sessions", "T1", "U1.session")
	// A file someone loosened stays private once replaced.
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), append(second, "--force"), &bytes.Buffer{}, env); err != nil {
		t.Fatalf("with --force: %v", err)
	}
	if info, _ := os.Stat(file); info.Mode().Perm() != 0o600 {
		t.Errorf("after --force the file has mode %v", info.Mode().Perm())
	}
	data, err := (&session.Loader{Storage: &session.FileStorage{Path: file}}).Load(context.Background())
	if err != nil || data.AuthKey[0] != 2 {
		t.Errorf("after --force: %v", err)
	}
}

func TestABadImportIsRefusedAndWritesNothing(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd)
	env := func(string) string { return "" }
	notTdata := t.TempDir()
	for name, args := range map[string][]string{
		"an account not in the configuration": {"--account", "U9", "--session-file", secretFile(t, telethonString(t, 1))},
		"no source":                           {"--account", "U1"},
		"two sources":                         {"--account", "U1", "--session-file", secretFile(t, telethonString(t, 1)), "--tdata", notTdata},
		"a string that is no session":         {"--account", "U1", "--session-file", secretFile(t, "hello")},
		"a folder that is no tdata":           {"--account", "U1", "--tdata", notTdata},
	} {
		err := run(context.Background(), append([]string{"import", "--config", path}, args...), &bytes.Buffer{}, env)
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), "sessions", "T1")); !os.IsNotExist(err) {
		t.Errorf("a refused import left files: %v", err)
	}
}

func TestTheLiveConnectorTakesTheConnectionSettings(t *testing.T) {
	path, _ := writeConfig(t, config.EngineGotd, map[string]any{
		"connection": map[string]any{"idle_minutes": 5},
		"accounts":   []map[string]any{{"tenant": "T1", "id": "U1", "session": map[string]any{"string_file": "s.txt"}}},
	})
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"TELEGRAM_API_ID": "1", "TELEGRAM_API_HASH": "h"}
	inst, err := build(t.Context(), cfg, func(k string) string { return env[k] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer inst.close()
	if inst.live.Idle != 5*time.Minute || inst.live.Engine.Demand == nil {
		t.Errorf("idle %v, demand set %v", inst.live.Idle, inst.live.Engine.Demand != nil)
	}
	src, ok := inst.live.Sources[engine.Account{Tenant: "T1", User: "U1"}]
	if !ok || src.StringFile != filepath.Join(filepath.Dir(path), "s.txt") {
		t.Errorf("sources: %+v", inst.live.Sources)
	}
}

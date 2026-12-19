package main

import (
	"bytes"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testPlan() servicePlan {
	return servicePlan{
		Exe:      "/opt/gramux bin/gramux",
		Config:   "/Users/me/Library/Application Support/gramux/live.json",
		APIID:    "12345",
		HashFile: "/Users/me/.config/gramux/api_hash",
		LogFile:  "/Users/me/Library/Logs/gramux.log",
	}
}

func TestRenderLaunchdIsWellFormedAndHoldsNoHash(t *testing.T) {
	const secret = "deadbeefsecrethash"
	p := testPlan()
	out := renderLaunchd(serviceName, p)
	if strings.Contains(string(out), secret) {
		t.Fatal("plist must not contain the API hash")
	}
	// Well-formed XML: a full decode must succeed.
	dec := xml.NewDecoder(bytes.NewReader(out))
	for {
		_, err := dec.Token()
		if err != nil {
			if err.Error() != "EOF" {
				t.Fatalf("plist is not well-formed XML: %v", err)
			}
			break
		}
	}
	s := string(out)
	for _, want := range []string{
		"<string>/opt/gramux bin/gramux</string>",
		"<string>serve</string>",
		"<string>/Users/me/Library/Application Support/gramux/live.json</string>",
		"<key>TELEGRAM_API_HASH_FILE</key>",
		"<string>/Users/me/.config/gramux/api_hash</string>",
		"<key>ExitTimeOut</key>",
		"<key>SuccessfulExit</key>",
		"<string>--log-file</string>",
		unitMark,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("plist missing %q", want)
		}
	}
}

func TestRenderLaunchdEscapesXML(t *testing.T) {
	p := testPlan()
	p.Config = `/x/a&b<c>.json`
	out := string(renderLaunchd(serviceName, p))
	if strings.Contains(out, "a&b<c>") {
		t.Fatal("special characters must be escaped in the plist")
	}
	if !strings.Contains(out, "a&amp;b&lt;c&gt;.json") {
		t.Fatal("expected escaped path in plist")
	}
}

func TestRenderSystemdQuotesAndTargets(t *testing.T) {
	p := testPlan()
	p.Config = `/x/100%/$HOME "q".json`
	out := string(renderSystemd(p))
	// Specifiers and variables are escaped, and the spaced path stays one argument.
	if !strings.Contains(out, `"/x/100%%/$$HOME \"q\".json"`) {
		t.Fatalf("config path not escaped as one argument:\n%s", out)
	}
	if !strings.Contains(out, `ExecStart="/opt/gramux bin/gramux" "serve" "--config"`) {
		t.Fatalf("ExecStart not quoted per argument:\n%s", out)
	}
	if !strings.Contains(out, "WantedBy=default.target") {
		t.Fatal("user unit must target default.target, not multi-user.target")
	}
	if strings.Contains(out, "multi-user") {
		t.Fatal("user unit must not use multi-user.target")
	}
	p.HashFile = "/x/a$b/api_hash" // a dollar is only a dollar there
	if out := string(renderSystemd(p)); !strings.Contains(out, `Environment="TELEGRAM_API_HASH_FILE=/x/a$b/api_hash"`) {
		t.Fatalf("a dollar in the environment:\n%s", out)
	}
	if !strings.Contains(out, `Environment="TELEGRAM_API_HASH_FILE=/Users/me/.config/gramux/api_hash"`) {
		t.Fatalf("missing hash file environment:\n%s", out)
	}
}

func TestSystemdQuote(t *testing.T) {
	cases := map[string]string{
		`plain`: `"plain"`,
		`a b`:   `"a b"`,
		`a"b`:   `"a\"b"`,
		`a\b`:   `"a\\b"`,
		`$x`:    `"$$x"`,
		`%h`:    `"%%h"`,
	}
	for in, want := range cases {
		if got := systemdQuote(in); got != want {
			t.Errorf("systemdQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestEnsureHashFileWritesOnceAndRefusesShared(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "api_hash")
	c := &cli{out: &bytes.Buffer{}, getenv: func(k string) string {
		if k == "TELEGRAM_API_HASH" {
			return testAPIHash
		}
		return ""
	}}
	if _, err := c.ensureHashFile(path); err != nil {
		t.Fatalf("first write: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(raw)) != testAPIHash {
		t.Fatalf("hash file content = %q, %v", raw, err)
	}
	// Without the environment the file is kept as it is.
	c.getenv = func(string) string { return "" }
	if _, err := c.ensureHashFile(path); err != nil {
		t.Fatalf("existing file: %v", err)
	}
	// A new hash in the environment replaces it; one that is no hash is refused.
	newer := "fedcba9876543210fedcba9876543210"
	c.getenv = func(k string) string { return map[string]string{"TELEGRAM_API_HASH": newer}[k] }
	if _, err := c.ensureHashFile(path); err != nil {
		t.Fatalf("new hash: %v", err)
	}
	if raw, _ := os.ReadFile(path); strings.TrimSpace(string(raw)) != newer {
		t.Fatalf("the new hash was not written: %q", raw)
	}
	c.getenv = func(k string) string { return map[string]string{"TELEGRAM_API_HASH": "123:bot-token"}[k] }
	if _, err := c.ensureHashFile(path); err == nil {
		t.Fatal("a bot token was written as the hash")
	}
	c.getenv = func(string) string { return "" }
	if isUnixLike() {
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := c.ensureHashFile(path); err == nil {
			t.Fatal("a group- or world-readable hash file must be refused")
		}
		// A hash is never written into a file that others can read.
		c.getenv = func(k string) string { return map[string]string{"TELEGRAM_API_HASH": testAPIHash}[k] }
		open, err := os.Open(path) // as somebody who had it open would
		if err != nil {
			t.Fatal(err)
		}
		defer open.Close()
		if _, err := c.ensureHashFile(path); err != nil {
			t.Fatal(err)
		}
		if raw, _ := io.ReadAll(open); strings.Contains(string(raw), testAPIHash) {
			t.Error("the hash went into the shared file")
		}
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("the hash file: %v %v", st.Mode(), err)
		}
	}
}

func TestEnsureHashFileNeedsHashOnFirstUse(t *testing.T) {
	c := &cli{out: &bytes.Buffer{}, getenv: func(string) string { return "" }}
	_, err := c.ensureHashFile(filepath.Join(t.TempDir(), "api_hash"))
	if err == nil || !strings.Contains(err.Error(), "TELEGRAM_API_HASH") {
		t.Fatalf("want a hint to set TELEGRAM_API_HASH, got %v", err)
	}
}

func isUnixLike() bool { return os.PathSeparator == '/' }

func TestRenderLauncherEscapesPercentAndKeepsLog(t *testing.T) {
	p := testPlan()
	p.Exe = `C:\Program Files\gramux\gramux.exe`
	p.Config = `C:\Users\me\100%\.config\gramux\config.json`
	p.HashFile = `C:\Users\me\.config\gramux\api_hash`
	p.LogFile = `C:\Users\me\AppData\Local\gramux\gramux.log`
	out := string((taskManager{}).render(p))
	if !strings.Contains(out, `set "TELEGRAM_API_HASH_FILE=C:\Users\me\.config\gramux\api_hash"`) {
		t.Fatalf("hash file not set:\n%s", out)
	}
	if !strings.Contains(out, `C:\Users\me\100%%\.config`) {
		t.Fatalf("percent sign not doubled for batch:\n%s", out)
	}
	if !strings.Contains(out, `"C:\Program Files\gramux\gramux.exe" serve --config`) {
		t.Fatalf("exe not quoted:\n%s", out)
	}
	if !strings.Contains(out, `--log-file "C:\Users\me\AppData\Local\gramux\gramux.log" > "C:\Users\me\AppData\Local\gramux\gramux.log.start" 2>&1`) {
		t.Fatalf("log missing:\n%s", out)
	}
	if !strings.Contains(out, "chcp 65001") || !strings.Contains(out, "GEQ 10 set RETRIES=0") {
		t.Fatalf("paths in UTF-8, or a new count after a good run, missing:\n%s", out)
	}
	if !strings.Contains(out, "set /a RETRIES+=1") || !strings.Contains(out, "GEQ 10") {
		t.Fatalf("launcher must give up after ten failures:\n%s", out)
	}
	if !strings.Contains(out, "if %ERRORLEVEL% EQU 0 exit /b 0") || !strings.Contains(out, "goto again") {
		t.Fatalf("launcher must restart gramux after an error:\n%s", out)
	}
	if strings.Contains(out, "deadbeef") {
		t.Fatal("launcher must not hold the hash")
	}
}

func TestRenderTaskIsLogonTriggeredAndLeavesRestartsToTheLauncher(t *testing.T) {
	out := string(renderTask(`C:\u\gramux\run-gramux.cmd`, `PC\me & co`))
	for _, want := range []string{
		"<LogonTrigger>",
		"<LogonType>InteractiveToken</LogonType>",
		"<RunLevel>LeastPrivilege</RunLevel>",
		"<Command>cmd.exe</Command>",
		`/c "C:\u\gramux\run-gramux.cmd"`,
		"PC\\me &amp; co",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("task XML missing %q", want)
		}
	}
	if strings.Contains(out, "RestartOnFailure") {
		t.Error("the task restarts what the launcher gave up")
	}
	if !strings.Contains(out, `encoding="UTF-16"`) {
		t.Fatal("task declares the wrong encoding")
	}
}

func TestUTF16LEHasBOMAndDecodes(t *testing.T) {
	b := utf16LE("ab€")
	if len(b) < 2 || b[0] != 0xFF || b[1] != 0xFE {
		t.Fatalf("missing byte-order mark: % x", b[:2])
	}
	// Decode the little-endian code units back.
	var got []rune
	for i := 2; i+1 < len(b); i += 2 {
		got = append(got, rune(uint16(b[i])|uint16(b[i+1])<<8))
	}
	if string(got) != "ab€" {
		t.Fatalf("decoded %q", string(got))
	}
}

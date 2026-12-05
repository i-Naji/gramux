package main

import (
	"bytes"
	"context"
	"strings"

	"testing"

	"github.com/i-Naji/gramux/internal/config"
)

func TestTheTokenCommandPrintsATokenAndItsHash(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"token"}, &out, func(string) string { return "" }); err != nil {
		t.Fatal(err)
	}
	var token, hash string
	for _, line := range strings.Split(out.String(), "\n") {
		if v, ok := strings.CutPrefix(line, "token:  "); ok {
			token = v
		}
		if v, ok := strings.CutPrefix(line, "sha256: "); ok {
			hash = v
		}
	}
	if token == "" || hash != config.Hash(token) {
		t.Errorf("output:\n%s", out.String())
	}
}

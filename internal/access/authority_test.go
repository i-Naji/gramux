package access_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/oauth"
	"github.com/i-Naji/gramux/internal/testkit"
)

func TestTheAuthorityAnswersForBothKindsOfToken(t *testing.T) {
	ctx := context.Background()
	cfg, err := config.Parse([]byte(`{"listen":"127.0.0.1:8787","database":"db","sessions":"s","engine":"gotd","owner_bot":"bot",
		"accounts":[{"tenant":"T","id":"main"},{"tenant":"T","id":"bot","kind":"bot","bot_token_file":"b"}],
		"tokens":[{"name":"claude","sha256":"`+config.Hash("gmx_a")+`","tenant":"T","accounts":["main"],"scopes":["chats"]}],
		"oauth":{"issuer":"https://gramux.example","accesses":["claude"]}}`), "/c/config.json")
	if err != nil {
		t.Fatal(err)
	}
	a := &access.Authority{Config: cfg}
	static, err := a.Authenticate("gmx_a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Current(ctx, "T", static.Credential); err != nil {
		t.Error("a static token is not current")
	}
	if _, err := a.Authenticate(oauth.Prefix + "x"); !errors.Is(err, app.ErrUnknownToken) || a.ResourceMetadata() != "" {
		t.Errorf("a token of OAuth where there is none: %v", err)
	}
	if _, err := a.Current(ctx, "T", "o:family"); err == nil {
		t.Error("a client of OAuth is current where there is none")
	}

	db := testkit.DB(t)
	a.OAuth = &oauth.Server{DB: db, Issuer: cfg.OAuth.Issuer, Accesses: cfg.OAuthAccesses}
	if _, err := db.Exec(`INSERT INTO oauth_token (hash, kind, client, access, expires, family, access_credential, grant_digest)
		VALUES (?, 'access', 'c', 'claude', ?, 'f', ?, ?), ('r', 'refresh', 'c', 'claude', ?, 'f', ?, ?)`,
		config.Hash(oauth.Prefix+"x"), time.Now().Add(time.Hour).Unix(), static.Credential, app.GrantDigest(static.Grant),
		time.Now().Add(time.Hour).Unix(), static.Credential, app.GrantDigest(static.Grant)); err != nil {
		t.Fatal(err)
	}
	client, err := a.Authenticate(oauth.Prefix + "x")
	if err != nil || client.Credential != "o:f" || client.Credential == static.Credential || client.Access != "claude" || client.Expires.IsZero() {
		t.Fatalf("a client of OAuth: %+v %v", client, err)
	}
	if g, err := a.Current(ctx, "T", "o:f"); err != nil || g.Name != "claude" {
		t.Errorf("a client of OAuth is not current: %+v", g)
	}
	if a.ResourceMetadata() == "" {
		t.Error("no metadata for remote clients")
	}
}

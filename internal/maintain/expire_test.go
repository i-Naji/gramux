package maintain

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
	saved "github.com/i-Naji/gramux/internal/files"
	"github.com/i-Naji/gramux/internal/testkit"
)

func TestRetentionLeavesAFilePublishedAgainInTheSameSecond(t *testing.T) {
	db, dir := testkit.DB(t), t.TempDir()
	ctx := context.Background()
	now := time.Now()
	store := saved.New(db, func() time.Time { return now })
	a := engine.Account{Tenant: "T", User: "a"}
	f := file{tenant: a.Tenant, account: a.User, name: "photo", created: now.Unix()}
	folder := filepath.Join(dir, a.Tenant, a.User, Managed)
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	save := func() {
		if err := store.Add(ctx, a, saved.File{Name: f.name, Chat: "user:1"}); err != nil {
			t.Fatal(err)
		}
	}
	save()
	unlock := saved.Lock()
	done := make(chan error, 1)
	go func() { done <- expire(ctx, db, root, f, slog.Default()) }()
	func() {
		defer unlock()
		save()
		if err := os.WriteFile(filepath.Join(folder, f.name), []byte("new"), 0600); err != nil {
			t.Fatal(err)
		}
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.Get(ctx, a, f.name); err != nil || !found {
		t.Errorf("replacement record: %v %v", found, err)
	}
	if got, err := os.ReadFile(filepath.Join(folder, f.name)); err != nil || string(got) != "new" {
		t.Errorf("replacement file: %q %v", got, err)
	}
}

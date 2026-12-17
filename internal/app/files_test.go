package app_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/private/privatetest"
)

var fetcher = policy.Grant{Name: "fetcher", Tenant: "T1", Accounts: []string{"U1"},
	Scopes: []string{policy.ScopeRead, policy.ScopeFiles}, ReadChats: []string{"user:501"}}

func fileWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.svc.Chats, w.svc.FilesDir = w.eng, filepath.Join(t.TempDir(), "files")
	return w
}

func TestAFileIsSavedPrivatelyUnderAPlainName(t *testing.T) {
	w := fileWorld(t)
	log := logged(w)
	saved, err := w.svc.DownloadFile(ctx, fetcher, "U1", "user:501", 9)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(saved.Path, w.svc.FilesDir) || filepath.Base(saved.Path) != "user_501-9-photo.jpg" {
		t.Errorf("saved at %s", saved.Path)
	}
	info, err := os.Stat(saved.Path)
	privatetest.Want(t, saved.Path)
	if err != nil || info.Size() != saved.Size {
		t.Errorf("the file: %v %v", info, err)
	}
	if !strings.Contains(log.String(), "file download") || !strings.Contains(log.String(), "bytes=") {
		t.Errorf("the log:\n%s", log.String())
	}
	// A name from Telegram cannot leave the folder.
	saved, err = w.svc.DownloadFile(ctx, fetcher, "U1", "user:501", 10)
	if err != nil {
		t.Fatal(err)
	}
	if rel, _ := filepath.Rel(w.svc.FilesDir, saved.Path); strings.Contains(rel, "..") || strings.ContainsAny(filepath.Base(saved.Path), `/\`) {
		t.Errorf("a hostile name was saved as %s", saved.Path)
	}
}

func TestDownloadsNeedTheScopeAndAReadableChat(t *testing.T) {
	w := fileWorld(t)
	noFiles := fetcher
	noFiles.Scopes = []string{policy.ScopeRead}
	otherChat := fetcher
	otherChat.ReadChats = []string{"user:502"}
	for name, g := range map[string]policy.Grant{"no files scope": noFiles, "a chat not on the list": otherChat} {
		if _, err := w.svc.DownloadFile(ctx, g, "U1", "user:501", 9); !errors.Is(err, policy.ErrForbidden) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var input *app.InputError
	if _, err := w.svc.DownloadFile(ctx, fetcher, "U1", "user:501", 0); !errors.As(err, &input) || input.Field != "message_id" {
		t.Errorf("no message: %v", err)
	}
	w.svc.MaxFile = 10
	if _, err := w.svc.DownloadFile(ctx, fetcher, "U1", "user:501", 9); !errors.Is(err, engine.ErrTooLarge) {
		t.Errorf("over the cap: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Join(w.svc.FilesDir, "T1", "U1", app.ManagedFolder)); len(entries) != 0 {
		t.Errorf("a refused download left %d files", len(entries))
	}
}

func TestViewRefusesWhatItCouldNotShow(t *testing.T) {
	w := fileWorld(t)
	if _, err := w.svc.ViewFile(ctx, fetcher, "U1", "user:501", 9, 1); !errors.Is(err, engine.ErrTooLarge) {
		t.Errorf("a file over the view limit: %v", err)
	}
	if _, err := w.svc.ViewFile(ctx, fetcher, "U1", "user:501", 9, 20<<20); err != nil {
		t.Errorf("within it: %v", err)
	}
}

// A file may be as large as Telegram allows the account, and no larger
// than the instance's own cap when one is set.
func TestDownloadsFollowTheAccountsLimit(t *testing.T) {
	w := fileWorld(t)
	w.svc.Chats = w.eng
	w.svc.MaxFile = 0
	if _, err := w.svc.DownloadFile(ctx, fetcher, "U1", "user:501", 9); err != nil {
		t.Fatalf("a 3000-byte photo with no cap of our own: %v", err)
	}
	w.eng.Limits.Download = 2000
	if _, err := w.svc.DownloadFile(ctx, fetcher, "U1", "user:501", 9); app.Code(err) != "file_too_large" {
		t.Errorf("over the account's limit: %v", err)
	}
	w.eng.Limits.Download = engine.MaxDownload
	w.svc.MaxFile = 1000
	if _, err := w.svc.DownloadFile(ctx, fetcher, "U1", "user:501", 9); app.Code(err) != "file_too_large" {
		t.Errorf("over the instance's cap: %v", err)
	}
}

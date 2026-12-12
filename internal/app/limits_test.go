package app_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
)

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

func TestUploadsFollowTheAccountsLimit(t *testing.T) {
	w, folder := fileSendWorld(t)
	w.svc.Chats = w.eng
	if err := os.WriteFile(filepath.Join(folder, "four.bin"), []byte("1234"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.eng.Limits.Upload = 3
	if _, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", app.FileSendRequest{Path: "owner/four.bin"}); app.Code(err) != "file_too_large" {
		t.Errorf("over the account's limit: %v", err)
	}
	w.eng.Limits.Upload = 4
	if _, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", app.FileSendRequest{Path: "owner/four.bin"}); err != nil {
		t.Errorf("at the account's limit: %v", err)
	}
}

package app_test

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/fake"
	"github.com/i-Naji/gramux/internal/journal"
	"github.com/i-Naji/gramux/internal/policy"
)

var filer = policy.Grant{Name: "filer", Tenant: "T1", Accounts: []string{"U1"}, Scopes: []string{policy.ScopeSend, policy.ScopeFiles, policy.ScopeRead},
	ReadChats: []string{"user:501"}, SendTo: []string{"user:502"}}

func fileSendWorld(t *testing.T) (*world, string) {
	t.Helper()
	w := newWorld(t)
	w.svc.Chats = w.eng
	w.svc.Actions = journal.NewStore(w.db, w.clk.Now)
	w.svc.FilesDir = filepath.Join(t.TempDir(), "files")
	folder := filepath.Join(w.svc.FilesDir, "T1", "U1", app.OwnerFolder)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	return w, folder
}

func TestAFileFromTheFilesFolderIsSentOnce(t *testing.T) {
	w, folder := fileSendWorld(t)
	if err := os.WriteFile(filepath.Join(folder, "report.pdf"), []byte("%PDF report"), 0o600); err != nil {
		t.Fatal(err)
	}
	in := app.FileSendRequest{Path: "owner/report.pdf", Caption: "the report", ReplyTo: 20, IdempotencyKey: "r"}
	res, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", in)
	if err != nil || res.State != app.ActionDone || res.MessageID == 0 {
		t.Fatalf("send: %+v %v", res, err)
	}
	got := w.eng.LastFile
	if got.Chat != "user:502" || got.Name != "report.pdf" || got.MimeType != "application/pdf" || string(got.Data) != "%PDF report" ||
		got.Caption != "the report" || got.ReplyTo != 20 || got.Photo {
		t.Errorf("the engine got %+v", got)
	}
	again, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", in)
	if err != nil || !again.Repeated || w.eng.Calls["send_file:user:502"] != 1 {
		t.Errorf("the same key again: %+v %v, %d sends", again, err, w.eng.Calls["send_file:user:502"])
	}
}

func TestAFileGivenInlineIsSent(t *testing.T) {
	w, _ := fileSendWorld(t)
	sender := filer
	sender.Scopes = []string{policy.ScopeSend} // no files scope needed for bytes in the request
	sender.ReadChats = nil
	data := base64.StdEncoding.EncodeToString([]byte{0xff, 0xd8, 0xff, 0xe0, 'j', 'p', 'g'})
	res, err := w.svc.ChatSendFile(ctx, sender, "U1", "user:502", app.FileSendRequest{Data: data, Name: "../cat.jpg", As: "photo"})
	if err != nil || res.State != app.ActionDone {
		t.Fatalf("send: %+v %v", res, err)
	}
	if got := w.eng.LastFile; got.Name != "cat.jpg" || got.MimeType != "image/jpeg" || !got.Photo || len(got.Data) != 7 {
		t.Errorf("the engine got %+v", got)
	}
	// The type is named plainly, without parameters such as a charset.
	text := base64.StdEncoding.EncodeToString([]byte("a note"))
	if _, err := w.svc.ChatSendFile(ctx, sender, "U1", "user:502", app.FileSendRequest{Data: text, Name: "note.txt"}); err != nil {
		t.Fatal(err)
	}
	if got := w.eng.LastFile.MimeType; got != "text/plain" {
		t.Errorf("a text file is sent as %q", got)
	}
}

// A path names a file in the account's own files folder and nothing else.
func TestAPathCannotLeaveTheFilesFolder(t *testing.T) {
	w, folder := fileSendWorld(t)
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(folder, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(w.svc.FilesDir, "T1", "U2"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.svc.FilesDir, "T1", "U2", "theirs.txt"), []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	// What lies about from before is nobody's to send, and neither is a file
	// that is not on record.
	for _, loose := range []string{"../loose.txt", "../other/loose.txt", "../managed/loose.txt"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(folder, loose)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, loose), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var input *app.InputError
	for _, path := range []string{"owner/link.txt", "../U2/theirs.txt", "owner/../../U2/theirs.txt", outside, "owner/missing.txt", ".", "owner", "owner/..", "loose.txt", "other/loose.txt", "managed/loose.txt", "Owner/../managed/loose.txt"} {
		_, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", app.FileSendRequest{Path: path, Name: "x"})
		if !errors.As(err, &input) || input.Field != "path" {
			t.Errorf("%q: %v", path, err)
		}
	}
	if w.eng.Calls["send_file:user:502"] != 0 {
		t.Error("a file outside the folder was sent")
	}
	noFiles := filer
	noFiles.Scopes = []string{policy.ScopeSend}
	if err := os.WriteFile(filepath.Join(folder, "ok.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.ChatSendFile(ctx, noFiles, "U1", "user:502", app.FileSendRequest{Path: "owner/ok.txt"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a path without the files scope: %v", err)
	}
}

func TestASentFileIsChecked(t *testing.T) {
	w, folder := fileSendWorld(t)
	if err := os.WriteFile(filepath.Join(folder, "report.pdf"), []byte("%PDF"), 0o600); err != nil {
		t.Fatal(err)
	}
	ok := base64.StdEncoding.EncodeToString([]byte("hello"))
	var input *app.InputError
	for field, in := range map[string]app.FileSendRequest{
		"path":     {},
		"data":     {Data: "not base64!", Name: "a.txt"},
		"name":     {Data: ok},
		"as":       {Path: "owner/report.pdf", As: "photo"},
		"caption":  {Data: ok, Name: "a.txt", Caption: strings.Repeat("c", 1100)},
		"reply_to": {Data: ok, Name: "a.txt", ReplyTo: -1},
	} {
		if _, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", in); !errors.As(err, &input) || input.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
	if _, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", app.FileSendRequest{Path: "owner/report.pdf", Data: ok, Name: "a"}); !errors.As(err, &input) || input.Field != "path" {
		t.Errorf("both a path and data: %v", err)
	}
	big := base64.StdEncoding.EncodeToString(make([]byte, app.MaxFileData+1))
	if _, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", app.FileSendRequest{Data: big, Name: "big.bin"}); !errors.As(err, &input) || input.Field != "data" {
		t.Errorf("data over the limit: %v", err)
	}
	w.svc.MaxFile = 3
	if _, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", app.FileSendRequest{Path: "owner/report.pdf"}); app.Code(err) != "file_too_large" {
		t.Errorf("a file over the instance's limit: %v", err)
	}
	if _, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:501", app.FileSendRequest{Data: ok, Name: "a.txt"}); !errors.Is(err, policy.ErrForbidden) {
		t.Errorf("a chat off the send list: %v", err)
	}
}

// No answer to the send: it is asked again with the file already up.
func TestARetriedFileIsNotUploadedAgain(t *testing.T) {
	w, folder := fileSendWorld(t)
	if err := os.WriteFile(filepath.Join(folder, "report.pdf"), []byte("%PDF"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.eng.LoseNextSendAnswer()
	res, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", app.FileSendRequest{Path: "owner/report.pdf", IdempotencyKey: "r"})
	if err != nil || res.State != app.ActionDone {
		t.Fatalf("send: %+v %v", res, err)
	}
	if up, sent := w.eng.Calls["upload"], w.eng.Calls["send_file:user:502"]; up != 1 || sent != 1 {
		t.Errorf("%d uploads and %d sends, want one of each", up, sent)
	}
}

// A file that changes after it was looked at is not sent under what the
// journal says it is.
func TestAFileThatChangedIsNotSent(t *testing.T) {
	w, folder := fileSendWorld(t)
	path := filepath.Join(folder, "notes.txt")
	if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.eng.BeforeUpload = func() { _ = os.WriteFile(path, []byte("something else"), 0o600) }
	if _, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", app.FileSendRequest{Path: "owner/notes.txt"}); app.Code(err) != "not_sent" {
		t.Errorf("a changed file: %v", err)
	}
	// Under the key of the first, a changed file is another request.
	w.eng.BeforeUpload = nil
	if _, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", app.FileSendRequest{Path: "owner/notes.txt", IdempotencyKey: "n"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("a third text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", app.FileSendRequest{Path: "owner/notes.txt", IdempotencyKey: "n"}); app.Code(err) != "key_reused" {
		t.Errorf("another text under the same key: %v", err)
	}
}

// clumsy panics while it uploads.
type clumsy struct{ *fake.Engine }

func (clumsy) Upload(context.Context, engine.Account, string, engine.OutFile) (engine.Upload, error) {
	panic("odd file")
}

func TestAnUploadThatPanicsSendsNothing(t *testing.T) {
	w := sendWorld(t)
	w.svc.Chats = clumsy{w.eng}
	_, err := w.svc.ChatSendFile(ctx, filer, "U1", "user:502", app.FileSendRequest{Data: "eA==", Name: "a.txt", IdempotencyKey: "r"})
	if app.Code(err) != "not_sent" || w.eng.SentTo("user:502") != 0 {
		t.Errorf("send: %v", err)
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

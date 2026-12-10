package gotd_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/i-Naji/gramux/internal/engine"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

func TestAFileOfAChatIsDownloaded(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("0123456789abcdef"), 40_000) // 640 KB: several parts
	doc := srv.GiveFile(501, "report.pdf", "application/pdf", data)
	photo := srv.GivePhoto(501, bytes.Repeat([]byte{0xff}, 3000))
	var got bytes.Buffer
	info, err := l.Engine.DownloadFile(ctx, t1, "user:501", doc, 10<<20, &got)
	if err != nil {
		t.Fatalf("document: %v", err)
	}
	if !bytes.Equal(got.Bytes(), data) || info.Name != "report.pdf" || info.MimeType != "application/pdf" || info.Size != int64(len(data)) || info.Media != "file" {
		t.Errorf("document: %+v, %d bytes", info, got.Len())
	}
	got.Reset()
	info, err = l.Engine.DownloadFile(ctx, t1, "user:501", photo, 10<<20, &got)
	if err != nil || got.Len() != 3000 || info.Size != 3000 || info.Media != "photo" || info.MimeType != "image/jpeg" {
		t.Errorf("photo: %+v %v, %d bytes", info, err, got.Len())
	}
	// Over the cap nothing is fetched.
	before := srv.Calls()["get_file"]
	if _, err := l.Engine.DownloadFile(ctx, t1, "user:501", doc, 1000, &bytes.Buffer{}); !errors.Is(err, engine.ErrTooLarge) {
		t.Errorf("over the cap: %v", err)
	}
	if srv.Calls()["get_file"] != before {
		t.Error("a file over the cap was fetched")
	}
	// A message of another chat is not reached through this one, though
	// message IDs of private chats are shared.
	if _, err := l.Engine.DownloadFile(ctx, t1, "user:502", doc, 10<<20, &bytes.Buffer{}); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("another chat's message: %v", err)
	}
	// A message without a file.
	text := srv.Say(501, "just text")
	if _, err := l.Engine.DownloadFile(ctx, t1, "user:501", text, 10<<20, &bytes.Buffer{}); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a message without a file: %v", err)
	}
}

// Into a file, the parts are fetched several at a time and written where
// they belong.
func TestAFileIsFetchedInParallelIntoAFile(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 3<<20+12345)
	for i := range data {
		data[i] = byte(i * 7)
	}
	doc := srv.GiveFile(501, "big.bin", "application/octet-stream", data)
	f, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := l.Engine.DownloadFile(ctx, t1, "user:501", doc, 10<<20, f); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(f.Name())
	if !bytes.Equal(got, data) {
		t.Errorf("the file differs: %d bytes of %d", len(got), len(data))
	}
	if n := srv.MaxParallelParts(); n < 2 {
		t.Errorf("at most %d parts were fetched at once", n)
	}
}

// The size Telegram announces is checked before the download; what arrives
// is held to the cap as well, in case the two differ.
func TestAFileLargerThanAnnouncedIsCutOff(t *testing.T) {
	l := lane(t, filepath.Join(t.TempDir(), "svc.db"))
	srv := l.Servers[t1]
	if _, err := l.Engine.Chats(ctx, t1, engine.ChatQuery{}); err != nil {
		t.Fatal(err)
	}
	doc := srv.GiveFileAnnounced(501, "liar.bin", bytes.Repeat([]byte{9}, 600_000), 1000)
	f, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := l.Engine.DownloadFile(ctx, t1, "user:501", doc, 2000, f); !errors.Is(err, engine.ErrTooLarge) {
		t.Errorf("into a file: %v", err)
	}
	if _, err := l.Engine.DownloadFile(ctx, t1, "user:501", doc, 2000, &bytes.Buffer{}); !errors.Is(err, engine.ErrTooLarge) {
		t.Errorf("into a stream: %v", err)
	}
}

// A file reference runs out after a while; the message is read again for a
// new one and the download goes on.
func TestAnExpiredFileReferenceIsRefreshed(t *testing.T) {
	l, srv := listedLane(t)
	data := bytes.Repeat([]byte("0123456789"), 200_000)
	id := srv.GiveFile(501, "big.bin", "application/octet-stream", data)
	srv.Fault(tg.UploadGetFileRequestTypeID, tgerr.New(400, "FILE_REFERENCE_EXPIRED"), 1)
	var got bytes.Buffer
	if _, err := l.Engine.DownloadFile(ctx, t1, "user:501", id, 10<<20, &got); err != nil || !bytes.Equal(got.Bytes(), data) {
		t.Fatalf("download: %d bytes, %v", got.Len(), err)
	}
	// One that cannot be renewed ends.
	srv.Fault(tg.UploadGetFileRequestTypeID, tgerr.New(400, "FILE_REFERENCE_EXPIRED"), 50)
	if _, err := l.Engine.DownloadFile(ctx, t1, "user:501", id, 10<<20, &got); !errors.Is(err, engine.ErrRejected) {
		t.Errorf("a reference that stays expired: %v", err)
	}
}

// A chat off the list is not asked about, also one that needs no hash.
func TestAFileOfAChatOffTheListIsNotAskedFor(t *testing.T) {
	l, srv := listedLane(t)
	srv.Fault(tg.MessagesGetMessagesRequestTypeID, tgerr.New(400, "CHAT_ID_INVALID"), 1)
	var got bytes.Buffer
	if _, err := l.Engine.DownloadFile(ctx, t1, "chat:999", 101, 1<<20, &got); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a file of a chat off the list: %v", err)
	}
	if srv.Faulted() != 0 {
		t.Error("Telegram was asked for it")
	}
}

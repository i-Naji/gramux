package gotd_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/engine/gotd/script"
)

func outFile(name, mimeType string, data []byte) engine.OutFile {
	return engine.OutFile{Name: name, MimeType: mimeType, Size: int64(len(data)),
		Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }}
}

func uploadOf(t *testing.T, l *script.Lane, chat string, f engine.OutFile) engine.Upload {
	t.Helper()
	up, err := l.Engine.Upload(ctx, t1, chat, f)
	if err != nil {
		t.Fatal(err)
	}
	return up
}

func TestAFileIsUploadedAndSentOnce(t *testing.T) {
	l, srv := listedLane(t)
	data := bytes.Repeat([]byte("report "), 200_000) // 1.4 MB: several parts
	asked := srv.Say(502, "send it please")
	up := uploadOf(t, l, "user:502", outFile("report.pdf", "application/pdf", data))
	parts := srv.Calls()["save_part"]
	if parts < 3 {
		t.Errorf("the file went up in %d parts", parts)
	}
	id, err := l.Engine.SendFile(ctx, t1, "user:502", 700, up, "the report", engine.SendOptions{ReplyTo: asked})
	if err != nil || id == 0 {
		t.Fatalf("send: %d %v", id, err)
	}
	got := srv.FileOf(id)
	if !bytes.Equal(got.Data, data) || got.Name != "report.pdf" || got.MimeType != "application/pdf" || got.Photo {
		t.Errorf("Bob got %d bytes named %q (%s), photo %v", len(got.Data), got.Name, got.MimeType, got.Photo)
	}
	if got.Caption != "the report" || srv.ReplyOf(id) != asked || !srv.SentUnder(700) {
		t.Errorf("caption %q, reply to %d, under the stored identifier %v", got.Caption, srv.ReplyOf(id), srv.SentUnder(700))
	}
	// The same upload serves another attempt: nothing goes up again.
	if _, err := l.Engine.SendFile(ctx, t1, "user:502", 700, up, "the report", engine.SendOptions{ReplyTo: asked}); !errors.Is(err, engine.ErrDuplicateSend) {
		t.Errorf("the same identifier again: %v", err)
	}
	if n := srv.Calls()["save_part"]; n != parts {
		t.Errorf("%d more parts went up for a second attempt", n-parts)
	}
	photo := outFile("cat.jpg", "image/jpeg", []byte("jpeg bytes"))
	photo.Kind = engine.AsPhoto
	pid, err := l.Engine.SendFile(ctx, t1, "chat:601", 701, uploadOf(t, l, "chat:601", photo), "", engine.SendOptions{})
	if err != nil || !srv.FileOf(pid).Photo || string(srv.FileOf(pid).Data) != "jpeg bytes" {
		t.Errorf("a photo to the group: %+v %v", srv.FileOf(pid), err)
	}
	parts = srv.Calls()["save_part"]
	if _, err := l.Engine.Upload(ctx, t1, "chat:999", photo); !errors.Is(err, engine.ErrNotFound) {
		t.Errorf("a chat off the list: %v", err)
	}
	if n := srv.Calls()["save_part"]; n != parts {
		t.Error("a file was uploaded for a chat off the list")
	}
}

// An upload that fails sent nothing.
func TestAFailedUploadSentNothing(t *testing.T) {
	l, srv := listedLane(t)
	srv.Fault(tg.MessagesUploadMediaRequestTypeID, tgerr.New(400, "MEDIA_INVALID"), 1)
	if _, err := l.Engine.Upload(ctx, t1, "user:502", outFile("a.bin", "application/octet-stream", []byte("x"))); !errors.Is(err, engine.ErrNotSent) {
		t.Errorf("a refused upload: %v", err)
	}
}

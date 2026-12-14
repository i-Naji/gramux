package fake

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/i-Naji/gramux/internal/engine"
)

// DownloadFile implements engine.FileFetcher: Alice's message 9 is a photo
// of 3000 bytes, message 10 a file whose name tries to leave its folder.
func (e *Engine) DownloadFile(_ context.Context, a engine.Account, chatID string, msgID int, max int64, w io.Writer) (engine.FileInfo, error) {
	e.mu.Lock()
	slow := e.Slow
	e.mu.Unlock()
	time.Sleep(slow)
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "file"); err != nil {
		return engine.FileInfo{}, err
	}
	var info engine.FileInfo
	switch {
	case chatID == "user:501" && msgID == 9:
		info = engine.FileInfo{Name: "photo.jpg", MimeType: "image/jpeg", Size: 3000, Media: "photo"}
	case chatID == "user:501" && msgID == 10:
		info = engine.FileInfo{Name: "../../.ssh/authorized_keys", MimeType: "text/plain", Size: 20, Media: "file"}
	default:
		return engine.FileInfo{}, fmt.Errorf("%w: no file", engine.ErrNotFound)
	}
	if info.Size > max {
		return info, engine.ErrTooLarge
	}
	_, err := w.Write(bytes.Repeat([]byte{1}, int(info.Size)))
	return info, err
}

// SentFile is a file sent to a chat, as the fake engine read it.
type SentFile struct {
	Chat, Name, MimeType, Caption string
	Data                          []byte
	Photo                         bool
	ReplyTo                       int
	Kind                          string
	Length                        time.Duration
	Side                          int
}

// Upload implements engine.FileSender: it reads the file whole.
func (e *Engine) Upload(_ context.Context, a engine.Account, chatID string, f engine.OutFile) (engine.Upload, error) {
	e.mu.Lock()
	err := e.inList(a, "upload", chatID)
	before, slow := e.BeforeUpload, e.SlowUpload
	e.Calls["upload"]++
	e.uploading++
	e.MaxUploads = max(e.MaxUploads, e.uploading)
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.uploading--
		e.mu.Unlock()
	}()
	if err != nil {
		return engine.Upload{}, err
	}
	time.Sleep(slow)
	if before != nil {
		before()
	}
	body, err := f.Open()
	if err != nil {
		return engine.Upload{}, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(body)
	if err != nil {
		return engine.Upload{}, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	return engine.Upload{Handle: SentFile{Chat: chatID, Name: f.Name, MimeType: f.MimeType, Data: data, Photo: f.Kind == engine.AsPhoto, Kind: f.Kind, Length: f.Length, Side: f.Side}}, nil
}

// take uses n identifiers from firstID once and returns the messages made
// under them. Like SendTo it can lose the answer of an applied send.
func (e *Engine) take(firstID int64, n int, what string) ([]int, error) {
	if e.chatSink == nil {
		e.chatSink = map[int64]int{}
		e.sent = map[int]sentMessage{}
	}
	for i := range n {
		if _, dup := e.chatSink[firstID+int64(i)]; dup {
			return nil, engine.ErrDuplicateSend
		}
	}
	out := make([]int, n)
	for i := range out {
		out[i] = 7000 + len(e.chatSink)
		e.chatSink[firstID+int64(i)] = out[i]
	}
	e.Calls[what]++
	if e.loseSend > 0 {
		e.loseSend--
		return nil, errors.New("connection reset")
	}
	return out, nil
}

// SendFile implements engine.FileSender once per identifier; LastFile
// keeps what was sent.
func (e *Engine) SendFile(_ context.Context, a engine.Account, chatID string, id int64, up engine.Upload, caption string, o engine.SendOptions) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.inList(a, "send_file", chatID); err != nil {
		return 0, err
	}
	ids, err := e.take(id, 1, "send_file:"+chatID)
	if err != nil {
		return 0, err
	}
	f := up.Handle.(SentFile)
	f.Caption, f.ReplyTo = caption, o.ReplyTo
	e.LastOptions = o
	e.LastFile = f
	e.sent[ids[0]] = sentMessage{chat: chatID, text: caption}
	return ids[0], nil
}

// FileLimits implements engine.ChatExtras with Limits.
func (e *Engine) FileLimits(_ context.Context, a engine.Account) (engine.FileLimits, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.gate(a, "limits"); err != nil {
		return engine.FileLimits{}, err
	}
	return e.Limits, nil
}

// SendAlbum implements engine.ChatExtras once per set of identifiers;
// LastAlbum keeps what was sent.
func (e *Engine) SendAlbum(_ context.Context, a engine.Account, chatID string, firstID int64, files []engine.Upload, caption string, o engine.SendOptions) ([]int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.inList(a, "album", chatID); err != nil {
		return nil, err
	}
	ids, err := e.take(firstID, len(files), "album:"+chatID)
	if err != nil {
		return nil, err
	}
	e.LastAlbum, e.LastOptions = nil, o
	for i, up := range files {
		f := up.Handle.(SentFile)
		f.ReplyTo = o.ReplyTo
		if i == 0 {
			f.Caption = caption
		}
		e.LastAlbum = append(e.LastAlbum, f)
	}
	return ids, nil
}

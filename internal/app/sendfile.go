package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/media"
	"github.com/i-Naji/gramux/internal/recovery"
)

// Limits of a sent file.
const (
	// MaxFileData is the most bytes a request carries itself, as base64.
	MaxFileData = 5 << 20
	// MaxPhoto is the largest image Telegram takes as a photo.
	MaxPhoto   = 10 << 20
	maxCaption = 1024 // UTF-16 units
	// MaxInlineImage is the largest downloaded image returned to a model as
	// an image, besides being saved.
	MaxInlineImage = 1 << 20
)

// FileSendRequest is a file for a chat of the send list: a file of the
// account's files folder, by Path relative to it, or the file's bytes in
// Data, as base64, with a Name. As is "photo" to send a JPEG, PNG or WebP
// image as a photo, which Telegram compresses, "voice" to send OGG sound in
// Opus as a voice note, or "video_note" to send a square MP4 as a round
// video.
type FileSendRequest struct {
	Path           string    `json:"path,omitempty"`
	Data           string    `json:"data,omitempty"`
	Name           string    `json:"name,omitempty"`
	As             string    `json:"as,omitempty"`
	Caption        string    `json:"caption,omitempty"`
	ReplyTo        int       `json:"reply_to,omitempty"`
	SendAt         time.Time `json:"send_at,omitzero"`
	IdempotencyKey string    `json:"idempotency_key,omitempty"`
}

var photoTypes = map[string]bool{"image/jpeg": true, "image/png": true, "image/webp": true}

// mimeOf names a file's type by its name, or failing that by its first bytes.
func mimeOf(name string, head []byte) string {
	t := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
	if t == "" {
		t = http.DetectContentType(head)
	}
	if plain, _, err := mime.ParseMediaType(t); err == nil {
		return plain
	}
	return "application/octet-stream"
}

// outFile finds what a request names, and what tells it from another file
// for the journal: the digest of bytes given inline, or the path, size and
// time of a file on disk, which is then read once, when it goes up. A file
// that changed by then is not sent.
func (s *Service) outFile(ctx context.Context, g Grant, a engine.Account, in FileSendRequest) (engine.OutFile, string, error) {
	var f engine.OutFile
	var mark string
	switch {
	case (in.Path == "") == (in.Data == ""):
		return f, "", bad("path", "names a file of the files folder, or data carries one: one of the two")
	case in.Data != "":
		data, err := base64.StdEncoding.DecodeString(in.Data)
		switch {
		case err != nil:
			return f, "", bad("data", "is not base64")
		case len(data) > MaxFileData:
			return f, "", bad("data", "is larger than %d bytes; put the file in the files folder and give its path", MaxFileData)
		case strings.TrimSpace(in.Name) == "":
			return f, "", bad("name", "is required with data")
		}
		sum := sha256.Sum256(data)
		mark = hex.EncodeToString(sum[:])
		f = engine.OutFile{Name: cleanName(in.Name), Size: int64(len(data)),
			Open: func() (io.ReadCloser, error) { return inMemory{bytes.NewReader(data)}, nil }}
		f.MimeType = mimeOf(f.Name, data[:min(len(data), 512)])
	default:
		if !g.Can(ScopeFiles) {
			return f, "", ErrForbidden
		}
		if s.FilesDir == "" {
			return f, "", ErrUnsupported
		}
		// The root refuses a path that leaves the folder, by "..", by an
		// absolute name or by a link.
		root, err := os.OpenRoot(filepath.Join(s.FilesDir, a.Tenant, a.User))
		if err != nil {
			return f, "", bad("path", "names no file of the files folder")
		}
		defer func() { _ = root.Close() }()
		file, err := root.Open(in.Path)
		if err != nil {
			return f, "", bad("path", "names no file of the files folder")
		}
		defer func() { _ = file.Close() }()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return f, "", bad("path", "names no file of the files folder")
		}
		max, err := s.fileLimit(ctx, a, true)
		if err != nil {
			return f, "", err
		}
		if info.Size() > max {
			return f, "", fmt.Errorf("%w: %d bytes, the limit is %d", engine.ErrTooLarge, info.Size(), max)
		}
		head := make([]byte, 512)
		n, _ := io.ReadFull(file, head)
		name := in.Name
		if strings.TrimSpace(name) == "" {
			name = filepath.Base(in.Path)
		}
		path := in.Path
		mark = fmt.Sprintf("%s %d %d", path, info.Size(), info.ModTime().UnixNano())
		dir := filepath.Join(s.FilesDir, a.Tenant, a.User)
		f = engine.OutFile{Name: cleanName(name), Size: info.Size(), MimeType: mimeOf(name, head[:n]),
			Open: func() (io.ReadCloser, error) {
				r, err := os.OpenRoot(dir)
				if err != nil {
					return nil, err
				}
				defer func() { _ = r.Close() }()
				again, err := r.Open(path)
				if err != nil {
					return nil, err
				}
				if now, err := again.Stat(); err != nil || now.Size() != info.Size() || !now.ModTime().Equal(info.ModTime()) {
					_ = again.Close()
					return nil, errors.New("the file changed while it was being sent")
				}
				return again, nil
			}}
	}
	f.Kind = in.As
	return f, mark, shape(&f)
}

// Telegram's limits for a round video.
const (
	maxRound       = 640
	maxRoundLength = time.Minute
)

// shape checks that a file can be shown the way its kind says, and reads
// what Telegram has to be told for it.
func shape(f *engine.OutFile) error {
	switch f.Kind {
	case "":
		return nil
	case engine.AsPhoto:
		if !photoTypes[f.MimeType] || f.Size > MaxPhoto {
			return bad("as", "photo takes a JPEG, PNG or WebP image of at most %d bytes", MaxPhoto)
		}
		return nil
	case engine.AsVoice, engine.AsVideoNote:
	default:
		return bad("as", "is photo, voice or video_note, or left out for a file")
	}
	body, err := f.Open()
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	at, ok := body.(io.ReaderAt)
	if !ok {
		return fmt.Errorf("app: %T cannot be read in places", body)
	}
	if f.Kind == engine.AsVoice {
		if f.Length, err = media.Voice(at, f.Size); err != nil {
			return bad("as", "voice takes an OGG file with Opus sound")
		}
		f.MimeType = "audio/ogg"
		return nil
	}
	v, err := media.ReadVideo(at, f.Size)
	if err != nil || v.Width != v.Height || v.Width > maxRound || v.Length > maxRoundLength {
		return bad("as", "video_note takes a square MP4 of at most %d by %d and one minute", maxRound, maxRound)
	}
	f.MimeType, f.Length, f.Side = "video/mp4", v.Length, v.Width
	return nil
}

// inMemory is a file whose bytes are at hand.
type inMemory struct{ *bytes.Reader }

func (inMemory) Close() error { return nil }

// ChatSendFile sends a file to a chat of the send list. It is journaled
// before it goes out and goes out under the journal's identifier, so a
// repeated key, or a retry after a lost answer, never sends a second copy.
func (s *Service) ChatSendFile(ctx context.Context, g Grant, account, chat string, in FileSendRequest) (res ActionResult, err error) {
	var f engine.OutFile
	c, err := s.enter("chat send file", g, account, sending(ScopeSend, chat))
	defer func() {
		c.done(err, "chat", chat, "bytes", f.Size, "as", in.As, "action", res.ActionID,
			"sent", res.MessageID, "repeated", res.Repeated, "state", res.State)
	}()
	if err != nil {
		return ActionResult{}, err
	}
	if err := s.reserved(ctx, c.a, chat, nil, in.ReplyTo); err != nil {
		return ActionResult{}, err
	}
	switch {
	case units(in.Caption) > maxCaption:
		return ActionResult{}, bad("caption", "is longer than Telegram's limit of %d", maxCaption)
	}
	if err := checkKey(in.IdempotencyKey); err != nil {
		return ActionResult{}, err
	}
	o, err := s.later(ctx, g, c.a, chat, in.SendAt, in.ReplyTo, in.IdempotencyKey)
	if err != nil {
		return ActionResult{}, err
	}
	f, mark, err := s.outFile(ctx, g, c.a, in)
	if err != nil {
		return ActionResult{}, err
	}
	request := struct {
		Name, File, Caption string
		Kind                string
		ReplyTo             int
		SendAt              time.Time `json:",omitzero"`
	}{f.Name, mark, in.Caption, f.Kind, in.ReplyTo, in.SendAt}
	ups := s.uploads(c.a, chat, f)
	return s.journaled(ctx, g, c.a, "file", chat, in.IdempotencyKey, request, func(id int64) (ActionResult, error) {
		up, err := ups(ctx)
		if err == nil {
			err = s.stillAsked(ctx) // the upload can have taken long
		}
		if err != nil {
			return ActionResult{}, err
		}
		sent := ActionResult{ScheduledFor: in.SendAt}
		err = s.inChat(ctx, c.a, chat, nil, in.ReplyTo, func(ctx context.Context) (_ []int, err error) {
			sent.MessageID, err = s.writer(c.a).SendFile(ctx, c.a, chat, id, up[0], in.Caption, o)
			return sentNow(in.SendAt, sent.MessageID), err
		})
		return sent, err
	})
}

// uploadsAtOnce is how many files of an album go up together.
const uploadsAtOnce = 3

// uploads returns a function that puts files on Telegram on its first call
// and returns the same uploads on later ones, so a send asked again does
// not upload again. A repeated key returns its outcome before any upload.
func (s *Service) uploads(a engine.Account, chat string, files ...engine.OutFile) func(ctx context.Context) ([]engine.Upload, error) {
	var ups []engine.Upload
	return func(ctx context.Context) ([]engine.Upload, error) {
		if ups != nil {
			return ups, nil
		}
		got := make([]engine.Upload, len(files))
		group, ctx := errgroup.WithContext(ctx)
		group.SetLimit(uploadsAtOnce)
		for i, f := range files {
			group.Go(func() error {
				err := recovery.Do(s.Log, "upload", func() (err error) {
					got[i], err = s.writer(a).Upload(ctx, a, chat, f)
					return err
				})
				if errors.Is(err, recovery.ErrPanic) {
					// The message comes after its files.
					err = fmt.Errorf("%w: %w", engine.ErrNotSent, err)
				}
				return err
			})
		}
		if err := group.Wait(); err != nil {
			return nil, err
		}
		ups = got
		return ups, nil
	}
}

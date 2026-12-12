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
	"strconv"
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

// The account's files folder has two parts. The service saves downloads and
// exports in managed, on record with the chat they came from; the owner puts
// files there for agents to send in owner.
const (
	ManagedFolder = "managed"
	OwnerFolder   = "owner"
)

var errNoFile = bad("path", "names no file of the files folder: a file in %s/ that the owner put there, or one in %s/ that was downloaded", OwnerFolder, ManagedFolder)

// inFolder finds the part of the files folder that a path is in, and its name
// there. A downloaded file goes only with the access to the chat it came from;
// one that is not on record could be from any.
func (s *Service) inFolder(ctx context.Context, g Grant, a engine.Account, path string) (dir, name string, err error) {
	folder := filepath.Join(s.FilesDir, a.Tenant, a.User)
	if filepath.IsAbs(path) { // as a download says where it is
		rel, err := filepath.Rel(folder, path)
		if err != nil {
			return "", "", errNoFile
		}
		path = rel
	}
	if !filepath.IsLocal(path) {
		return "", "", errNoFile
	}
	part, name, _ := strings.Cut(filepath.ToSlash(filepath.Clean(path)), "/")
	dir = filepath.Join(folder, part)
	switch {
	case name == "" || part != OwnerFolder && part != ManagedFolder:
		return "", "", errNoFile
	case !isFolder(dir):
		return "", "", errNoFile // not there, or a link to somewhere else
	case part == OwnerFolder:
		return dir, filepath.FromSlash(name), nil
	case s.Files == nil:
		return "", "", errNoFile
	}
	f, known, err := s.Files.Get(ctx, a, name)
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	if !known {
		return "", "", errNoFile
	}
	if !g.Can(ScopeRead) || !g.readable(f.Chat) {
		return "", "", ErrForbidden
	}
	// The service writes plain files there: a link was put in by someone else.
	if info, err := os.Lstat(filepath.Join(dir, name)); err != nil || !info.Mode().IsRegular() || info.Size() != f.Bytes {
		return "", "", errNoFile
	}
	return dir, name, nil
}

func isFolder(dir string) bool {
	info, err := os.Lstat(dir)
	return err == nil && info.IsDir()
}

// outFiles finds the files that a write names, with what tells each from
// another. One that is carried out after its approval sends the copies that
// waited with it.
func (s *Service) outFiles(ctx context.Context, c *call, in ...FileSendRequest) (files []engine.OutFile, marks []string, err error) {
	if files, waited, err := s.stagedFiles(ctx); err != nil || waited {
		for _, m := range files {
			marks = append(marks, m.Name+" "+strconv.FormatInt(m.Size, 10))
		}
		if m, _ := approvedFrom(ctx); err == nil {
			for i, f := range m.held.Files {
				marks[i] = f.SHA256
			}
			if len(files) != len(in) {
				err = errChanged
			}
		}
		return files, marks, err
	}
	for _, f := range in {
		file, mark, err := s.outFile(ctx, c.g, c.a, f)
		if err != nil {
			return nil, nil, err
		}
		files, marks = append(files, file), append(marks, mark)
	}
	return files, marks, nil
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
		dir, name, err := s.inFolder(ctx, g, a, in.Path)
		if err != nil {
			return f, "", err
		}
		// The root refuses a path that leaves the folder, by "..", by an
		// absolute name or by a link.
		root, err := os.OpenRoot(dir)
		if err != nil {
			return f, "", errNoFile
		}
		defer func() { _ = root.Close() }()
		file, err := root.Open(name)
		if err != nil {
			return f, "", errNoFile
		}
		defer func() { _ = file.Close() }()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return f, "", errNoFile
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
		called := in.Name
		if strings.TrimSpace(called) == "" {
			called = filepath.Base(name)
		}
		mark = fmt.Sprintf("%s %d %d", in.Path, info.Size(), info.ModTime().UnixNano())
		f = engine.OutFile{Name: cleanName(called), Size: info.Size(), MimeType: mimeOf(called, head[:n]),
			Open: func() (io.ReadCloser, error) {
				r, err := os.OpenRoot(dir)
				if err != nil {
					return nil, err
				}
				defer func() { _ = r.Close() }()
				again, err := r.Open(name)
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
	c, err := s.enter("chat send file", g, account, chat)
	defer func() {
		c.done(err, "chat", chat, "bytes", f.Size, "as", in.As, "action", res.ActionID,
			"sent", res.MessageID, "repeated", res.Repeated, "state", res.State)
	}()
	if err != nil {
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
	fs, marks, err := s.outFiles(ctx, c, in)
	if err != nil {
		return ActionResult{}, err
	}
	f = fs[0]
	c.files = fs
	c.on(nil, in.ReplyTo)
	fields := in
	fields.Data = "" // its digest stands for it
	parked, err := s.gate(ctx, c, fields, shown(fields))
	if err != nil || parked != nil {
		return parkedAction(c, parked), err
	}
	request := struct {
		Name, File, Caption string
		Kind                string
		ReplyTo             int
		SendAt              time.Time `json:",omitzero"`
	}{f.Name, marks[0], in.Caption, f.Kind, in.ReplyTo, in.SendAt}
	ups := s.uploads(c.a, chat, f)
	return s.journaled(ctx, c, "file", in.IdempotencyKey, request, func(id int64) (ActionResult, error) {
		up, err := ups(ctx)
		if err == nil {
			err = s.stillAsked(ctx) // the upload can have taken long
		}
		if err != nil {
			return ActionResult{}, err
		}
		sent := ActionResult{ScheduledFor: in.SendAt}
		err = s.perform(ctx, c, func(ctx context.Context) (_ []int, err error) {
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

package app

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/files"
)

// ScopeFiles allows downloading the files of messages in the chats on the
// grant's ReadChats list.
const ScopeFiles = "files"

// fileLimit is the largest file the account may fetch, or send with
// upload: what Telegram allows it, and the instance's MaxFile when set.
func (s *Service) fileLimit(ctx context.Context, a engine.Account, upload bool) (int64, error) {
	lim := engine.FileLimits{Upload: engine.MaxUpload, Download: engine.MaxDownload}
	if s.Chats != nil {
		var err error
		if lim, err = s.Chats.FileLimits(ctx, a); err != nil {
			return 0, err
		}
	}
	max := lim.Download
	if upload {
		max = lim.Upload
	}
	if s.MaxFile > 0 {
		max = min(max, s.MaxFile)
	}
	return max, nil
}

// SavedFile is a downloaded file.
type SavedFile struct {
	engine.FileInfo
	Path string `json:"path"`
	// SendPath names it for sending: "managed/…".
	SendPath string `json:"send_path"`
}

// cleanName keeps a file name from Telegram to plain letters, digits and
// ".-_", so it cannot name another folder or a hidden file.
func cleanName(name string) string {
	var b strings.Builder
	for _, r := range filepath.Base(name) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := strings.TrimLeft(b.String(), ".")
	if len(out) > 100 {
		out = out[len(out)-100:]
	}
	if out == "" {
		out = "file"
	}
	return out
}

// DownloadFile saves the file of one message to the files folder, readable
// only by the service's user, and returns where it is.
func (s *Service) DownloadFile(ctx context.Context, g Grant, account, chat string, msgID int) (saved SavedFile, err error) {
	return s.downloadFile(ctx, g, account, chat, msgID, 0)
}

// ViewFile is DownloadFile for a file to look at: one larger than most
// is refused before it is fetched.
func (s *Service) ViewFile(ctx context.Context, g Grant, account, chat string, msgID int, most int64) (SavedFile, error) {
	return s.downloadFile(ctx, g, account, chat, msgID, most)
}

func (s *Service) downloadFile(ctx context.Context, g Grant, account, chat string, msgID int, most int64) (saved SavedFile, err error) {
	c, err := s.enter("file download", g, account, chat)
	a := c.a
	defer func() {
		c.done(err, "chat", chat, "message", msgID, "bytes", saved.Size)
	}()
	if err != nil {
		return SavedFile{}, err
	}
	switch {
	case msgID <= 0:
		return SavedFile{}, bad("message_id", "is required")
	}
	if s.Chats == nil || s.FilesDir == "" {
		return SavedFile{}, ErrUnsupported
	}
	max, err := s.fileLimit(ctx, a, false)
	if err != nil {
		return SavedFile{}, err
	}
	if most > 0 {
		max = min(max, most)
	}
	if _, err := s.gate(ctx, c, nil, ""); err != nil {
		return SavedFile{}, err
	}
	saved.Path, saved.SendPath, saved.Size, err = s.saveAs(ctx, a, chat, func(w *os.File) (string, error) {
		info, err := s.Chats.DownloadFile(ctx, a, chat, msgID, max, w)
		saved.FileInfo = info
		return fileName(chat, strconv.Itoa(msgID), info.Name), err
	})
	if err != nil {
		return SavedFile{}, err
	}
	return saved, nil
}

// fileName names a file after the chat and what of it is in the file.
func fileName(chat, part, name string) string {
	return strings.ReplaceAll(chat, ":", "_") + "-" + part + "-" + cleanName(name)
}

// saveAs writes a file of a chat into the managed part of the account's folder,
// readable only by the service's user, and on record as that chat's. It appears
// there whole, under the name write returns, or not at all; with no name it is
// dropped. sendPath is how a caller names it to send it on.
func (s *Service) saveAs(ctx context.Context, a engine.Account, chat string, write func(w *os.File) (name string, err error)) (path, sendPath string, size int64, err error) {
	dir := filepath.Join(s.FilesDir, a.Tenant, a.User, ManagedFolder)
	if err := privateDir(dir); err != nil {
		return "", "", 0, err
	}
	tmp, err := os.CreateTemp(dir, ".download-*") // mode 0600
	if err != nil {
		return "", "", 0, err
	}
	defer os.Remove(tmp.Name())
	name, err := write(tmp)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil || name == "" {
		return "", "", 0, err
	}
	stat, err := os.Stat(tmp.Name())
	if err != nil {
		return "", "", 0, err
	}
	// On record first: a file that is not can be sent by nobody.
	if s.Files != nil {
		if err := s.Files.Add(ctx, a, files.File{Name: name, Chat: chat, Bytes: stat.Size()}); err != nil {
			return "", "", 0, err
		}
	}
	path = filepath.Join(dir, name)
	return path, ManagedFolder + "/" + name, stat.Size(), os.Rename(tmp.Name(), path)
}

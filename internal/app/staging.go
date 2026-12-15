package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/private"
)

// A file that waits for approval is copied to a folder of the service's own,
// and that copy is what is sent: what the owner approved cannot be exchanged
// meanwhile. The folder is beside the accounts' folders, where no file tool
// looks.
const stagingFolder = ".staging"

// fileMark is a file as the owner approves it.
type fileMark struct {
	Name     string `json:"name"`
	MimeType string `json:"mime_type,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
}

func showFiles(marks []fileMark) string {
	out := ""
	for _, m := range marks {
		kind := ""
		if m.Kind != "" {
			kind = ", as " + m.Kind
		}
		out += fmt.Sprintf("\nfile: %s (%s, %d bytes%s, SHA-256 %s…)", m.Name, m.MimeType, m.Size, kind, m.SHA256[:16])
	}
	return out
}

// copyMarked reads a file once, to w, and says what it was. It has to have the
// size that was checked.
func copyMarked(ctx context.Context, w io.Writer, f engine.OutFile) (fileMark, error) {
	m := fileMark{Name: f.Name, MimeType: f.MimeType, Kind: f.Kind, Size: f.Size}
	in, err := f.Open()
	if err != nil {
		return m, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	defer func() { _ = in.Close() }()
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, sum), io.LimitReader(whileAsked{ctx, in}, f.Size+1))
	if err != nil {
		return m, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	if n != f.Size {
		return m, fmt.Errorf("%w: the file changed while it was read", engine.ErrNotSent)
	}
	m.SHA256 = hex.EncodeToString(sum.Sum(nil))
	return m, nil
}

// whileAsked stops reading a large file when the call ends.
type whileAsked struct {
	ctx context.Context
	r   io.Reader
}

func (w whileAsked) Read(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.r.Read(p)
}

// markFiles says what files are now, by their whole content.
func markFiles(ctx context.Context, files []engine.OutFile) ([]fileMark, error) {
	var marks []fileMark
	for _, f := range files {
		m, err := copyMarked(ctx, io.Discard, f)
		if err != nil {
			return nil, err
		}
		marks = append(marks, m)
	}
	return marks, nil
}

// staged is a folder of copies that is not yet an approval's.
type staged struct {
	root string
	name string // "" for none
}

// stage copies the files of a write that is to wait.
func (s *Service) stage(ctx context.Context, files []engine.OutFile) (marks []fileMark, _ *staged, err error) {
	st := &staged{root: s.stagingRoot()}
	if len(files) == 0 {
		return nil, st, nil
	}
	if s.FilesDir == "" {
		return nil, st, fmt.Errorf("%w: a file can wait for approval only where there is a files folder", ErrUnsupported)
	}
	defer func() {
		if err != nil {
			st.drop()
		}
	}()
	if err := privateDir(st.root); err != nil {
		return nil, st, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return nil, st, err
	}
	name := "new-" + hex.EncodeToString(raw)
	if err := private.Mkdir(filepath.Join(st.root, name)); err != nil {
		return nil, st, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
	}
	st.name = name
	for i, f := range files {
		w, err := private.Create(filepath.Join(st.root, name, strconv.Itoa(i)))
		if err != nil {
			return nil, st, fmt.Errorf("%w: %w", engine.ErrNotSent, err)
		}
		m, err := copyMarked(ctx, w, f)
		if cerr := w.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("%w: %w", engine.ErrNotSent, cerr)
		}
		if err != nil {
			return nil, st, err
		}
		marks = append(marks, m)
	}
	return marks, st, nil
}

// stagedBytes is how much the files that wait take.
func (s *Service) stagedBytes() (total int64) {
	_ = filepath.WalkDir(s.stagingRoot(), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

func (s *Service) stagingRoot() string { return filepath.Join(s.FilesDir, stagingFolder) }

// privateDir makes a folder that only the service's user can look into, and
// takes no link for one.
func privateDir(dir string) error {
	if err := private.MkdirAll(dir); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	return private.Protect(dir)
}

// keep gives the copies to an approval.
func (st *staged) keep(id string) error {
	if st.name == "" {
		return nil
	}
	if err := private.Replace(filepath.Join(st.root, st.name), filepath.Join(st.root, id)); err != nil {
		return err
	}
	st.name = ""
	return nil
}

// drop removes copies that no approval took.
func (st *staged) drop() {
	if st.name != "" {
		_ = removeStaging(filepath.Join(st.root, st.name))
	}
}

// removeStaging gives Windows scanners time to release a file after its
// writer closed it. RemoveAll otherwise can leave one temporary copy behind.
func removeStaging(path string) error {
	var err error
	for wait := 5 * time.Millisecond; wait < time.Second; wait *= 2 {
		if err = os.RemoveAll(path); err == nil {
			return nil
		}
		time.Sleep(wait)
	}
	return err
}

// unstage removes the copies of an approval that is over.
func (s *Service) unstage(id string) {
	if s.FilesDir == "" || !stagedName.MatchString(id) {
		return
	}
	if err := removeStaging(filepath.Join(s.stagingRoot(), id)); err != nil {
		s.note("approval: removing the files that waited", err, "approval", id)
	}
}

// stagedFiles are the copies of the request that is being carried out, in the
// order they were given. ok is false when none is, or it has none.
func (s *Service) stagedFiles(ctx context.Context) (files []engine.OutFile, ok bool, err error) {
	m, carrying := approvedFrom(ctx)
	if !carrying || len(m.held.Files) == 0 {
		return nil, false, nil
	}
	if !stagedName.MatchString(m.ID) {
		return nil, false, errChanged
	}
	dir := filepath.Join(s.stagingRoot(), m.ID)
	for i, mark := range m.held.Files {
		path := filepath.Join(dir, strconv.Itoa(i))
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() != mark.Size {
			return nil, false, errChanged
		}
		f := engine.OutFile{Name: mark.Name, MimeType: mark.MimeType, Kind: mark.Kind, Size: mark.Size,
			Open: func() (io.ReadCloser, error) { return os.Open(path) }}
		if err := shape(&f); err != nil {
			return nil, false, errChanged
		}
		files = append(files, f)
	}
	return files, true, nil
}

// stagedName is what the folders of the staging folder are called. Anything
// else there is not the service's, and is left alone.
var (
	stagedName = regexp.MustCompile(`^[0-9a-f]{10}$`)
	newName    = regexp.MustCompile(`^new-[0-9a-f]{16}$`)
)

// copyTime is longer than copying files can take.
const copyTime = 2 * time.Hour

// sweepStaging removes the copies of approvals that are over, and those that a
// crash left before any approval had them.
func (s *Service) sweepStaging(ctx context.Context) {
	if s.FilesDir == "" {
		return
	}
	if info, err := os.Lstat(s.stagingRoot()); err != nil || !info.IsDir() {
		return
	}
	entries, err := os.ReadDir(s.stagingRoot())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.logWarn("files that waited not looked at", "err", err)
	}
	for _, e := range entries {
		switch name := e.Name(); {
		case newName.MatchString(name):
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > copyTime {
				_ = os.RemoveAll(filepath.Join(s.stagingRoot(), name))
			}
		case stagedName.MatchString(name):
			r, err := s.Approvals.Get(ctx, name)
			over := errors.Is(err, approval.ErrNotFound) || err == nil && !r.Open()
			if over {
				s.unstage(name)
			}
		}
	}
}

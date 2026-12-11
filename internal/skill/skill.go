// Package skill installs the embedded telegram skill into an agent's skills
// directory and removes it again. A manifest beside the files records what
// was installed, so that files the user has since edited are kept, and a
// directory that was not installed here is never touched.
package skill

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/i-Naji/gramux/internal/configfile"
)

// Name is the skill's directory and name.
const Name = "telegram"

// Manifest is the file that marks an installation.
const Manifest = ".gramux-skill.json"

// Targets are the user-level skills directories of the clients.
func Targets(home string) map[string]string {
	return map[string]string{
		"claude": filepath.Join(home, ".claude", "skills"),
		"codex":  filepath.Join(home, ".agents", "skills"),
	}
}

type manifest struct {
	Skill   string            `json:"skill"`
	Version string            `json:"version"`
	Files   map[string]string `json:"files"` // path → sha256 as installed
}

// Report says what an install or uninstall did, file by file.
type Report struct {
	Dir       string
	Written   []string // new or updated
	Unchanged []string
	Kept      []string // edited by the user, left alone
	Removed   []string
}

func (r Report) String() string {
	var b strings.Builder
	line := func(what string, files []string) {
		if len(files) > 0 {
			fmt.Fprintf(&b, "  %s: %s\n", what, strings.Join(files, ", "))
		}
	}
	line("written", r.Written)
	line("unchanged", r.Unchanged)
	line("kept (edited since installation)", r.Kept)
	line("removed", r.Removed)
	return b.String()
}

func sum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

func files(src fs.FS) (map[string][]byte, error) {
	out := map[string][]byte{}
	err := fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		out[p] = data
		return nil
	})
	return out, err
}

// fileState reads an installed file: its hash, or "" when it is missing.
// Anything other than a regular file is refused.
func fileState(p string) (string, error) {
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file; refusing to touch it", p)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return sum(data), nil
}

func readManifest(dir string) (*manifest, error) {
	file := filepath.Join(dir, Manifest)
	if fi, err := os.Lstat(file); err == nil && !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", file)
	}
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil || m.Skill != Name {
		return nil, fmt.Errorf("%s is not a manifest this tool can read", filepath.Join(dir, Manifest))
	}
	if m.Files == nil {
		m.Files = map[string]string{}
	}
	for rel := range m.Files {
		if rel == "." || rel == Manifest || !fs.ValidPath(rel) || !filepath.IsLocal(filepath.FromSlash(rel)) || strings.Contains(rel, "\\") {
			return nil, fmt.Errorf("invalid skill file path %q in %s", rel, file)
		}
	}
	return &m, nil
}

// checkDir accepts a missing directory or a real one; a symlink is refused.
func checkDir(dir string) (exists bool, err error) {
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return false, fmt.Errorf("%s is a symbolic link; install with --dir somewhere else or remove it", dir)
	}
	if !fi.IsDir() {
		return false, fmt.Errorf("%s is not a directory", dir)
	}
	return true, nil
}

// Install puts the skill in parent/telegram. Files installed earlier and
// not edited since are updated; edited ones are kept unless force is set.
func Install(src fs.FS, parent, version string, force bool) (Report, error) {
	dir := filepath.Join(parent, Name)
	rep := Report{Dir: dir}
	want, err := files(src)
	if err != nil {
		return rep, err
	}
	exists, err := checkDir(dir)
	if err != nil {
		return rep, err
	}
	m := &manifest{Skill: Name, Files: map[string]string{}}
	if exists {
		old, err := readManifest(dir)
		if err != nil {
			return rep, err
		}
		if old == nil {
			entries, err := os.ReadDir(dir)
			if err != nil {
				return rep, err
			}
			if len(entries) > 0 {
				return rep, fmt.Errorf("%s exists and was not installed by gramux; leave it, or install elsewhere with --dir", dir)
			}
		} else {
			m = old
		}
	}
	m.Version = version
	// Check everything before writing anything.
	type plan struct {
		rel  string
		data []byte
	}
	var writes []plan
	names := make([]string, 0, len(want))
	for rel := range want {
		names = append(names, rel)
	}
	sort.Strings(names)
	for _, rel := range names {
		data := want[rel]
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := checkParents(dir, rel); err != nil {
			return rep, err
		}
		have, err := fileState(p)
		if err != nil {
			return rep, err
		}
		installed, known := m.Files[rel]
		switch {
		case have == sum(data):
			rep.Unchanged = append(rep.Unchanged, rel)
			m.Files[rel] = have
		case have == "" || (known && have == installed) || force:
			writes = append(writes, plan{rel, data})
		default:
			// Edited since installation, or there before it.
			rep.Kept = append(rep.Kept, rel)
		}
	}
	var stale []string
	for rel, installed := range m.Files {
		if _, ok := want[rel]; ok {
			continue
		}
		p := filepath.Join(dir, filepath.FromSlash(rel))
		have, err := fileState(p)
		if err != nil {
			return rep, err
		}
		if have == installed || have == "" {
			stale = append(stale, rel)
		} else {
			rep.Kept = append(rep.Kept, rel)
		}
	}
	sort.Strings(stale)
	for _, w := range writes {
		p := filepath.Join(dir, filepath.FromSlash(w.rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return rep, err
		}
		if err := configfile.WriteAtomic(p, w.data, 0o644); err != nil {
			return rep, err
		}
		m.Files[w.rel] = sum(w.data)
		rep.Written = append(rep.Written, w.rel)
	}
	for _, rel := range stale {
		if err := os.Remove(filepath.Join(dir, filepath.FromSlash(rel))); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return rep, err
		}
		delete(m.Files, rel)
		rep.Removed = append(rep.Removed, rel)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return rep, err
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return rep, err
	}
	return rep, configfile.WriteAtomic(filepath.Join(dir, Manifest), append(raw, '\n'), 0o644)
}

// checkParents refuses a symlinked directory between dir and rel's file.
func checkParents(dir, rel string) error {
	cur := dir
	for _, part := range strings.Split(path.Dir(rel), "/") {
		if part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		if _, err := checkDir(cur); err != nil {
			return err
		}
	}
	return nil
}

// Uninstall removes the files of an installation that are as installed,
// keeps edited ones, and removes directories left empty.
func Uninstall(parent string, force bool) (Report, error) {
	dir := filepath.Join(parent, Name)
	rep := Report{Dir: dir}
	exists, err := checkDir(dir)
	if err != nil || !exists {
		return rep, err
	}
	m, err := readManifest(dir)
	if err != nil {
		return rep, err
	}
	if m == nil {
		return rep, fmt.Errorf("%s was not installed by gramux; remove it yourself if you mean to", dir)
	}
	rels := make([]string, 0, len(m.Files))
	for rel := range m.Files {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	for _, rel := range rels {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := checkParents(dir, rel); err != nil {
			return rep, err
		}
		have, err := fileState(p)
		if err != nil {
			return rep, err
		}
		switch {
		case have == "":
		case have == m.Files[rel] || force:
			if err := os.Remove(p); err != nil {
				return rep, err
			}
			rep.Removed = append(rep.Removed, rel)
		default:
			rep.Kept = append(rep.Kept, rel)
		}
	}
	if err := os.Remove(filepath.Join(dir, Manifest)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return rep, err
	}
	// Directories, deepest first; only empty ones go.
	var dirs []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	})
	slices.SortFunc(dirs, func(a, b string) int { return len(b) - len(a) })
	for _, d := range dirs {
		_ = os.Remove(d) // fails, as it should, when not empty
	}
	return rep, nil
}

// Installed reports whether parent holds an installation by this tool.
func Installed(parent string) bool {
	m, err := readManifest(filepath.Join(parent, Name))
	return err == nil && m != nil
}

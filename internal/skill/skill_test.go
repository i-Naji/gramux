package skill_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/i-Naji/gramux"
	"github.com/i-Naji/gramux/internal/skill"
)

func TestEmbeddedSkillIsPortable(t *testing.T) {
	src := gramux.Skill()
	raw, err := fs.ReadFile(src, "SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.HasPrefix(text, "---\nname: telegram\ndescription: ") {
		t.Errorf("front matter:\n%.200s", text)
	}
	for _, ref := range []string{"references/messaging.md", "references/bots.md", "references/research.md", "agents/openai.yaml"} {
		if _, err := fs.Stat(src, ref); err != nil {
			t.Error(err)
		}
	}
	// No paths of a particular machine.
	_ = fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := fs.ReadFile(src, p)
			if strings.Contains(string(b), "/Users/") || strings.Contains(string(b), "/Volumes/") {
				t.Errorf("%s holds a local path", p)
			}
		}
		return nil
	})
}

func TestUpgradeReplacesUneditedAndRemovesStaleFiles(t *testing.T) {
	parent := t.TempDir()
	v1 := fstest.MapFS{"SKILL.md": {Data: []byte("one")}, "references/old.md": {Data: []byte("old")}}
	v2 := fstest.MapFS{"SKILL.md": {Data: []byte("two")}, "references/new.md": {Data: []byte("new")}}
	if _, err := skill.Install(v1, parent, "1", false); err != nil {
		t.Fatal(err)
	}
	rep, err := skill.Install(v2, parent, "2", false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rep.Written, []string{"SKILL.md", "references/new.md"}) || !slices.Equal(rep.Removed, []string{"references/old.md"}) {
		t.Errorf("report %+v", rep)
	}
	if b, _ := os.ReadFile(filepath.Join(parent, "telegram", "SKILL.md")); string(b) != "two" {
		t.Error("not installed")
	}
	if _, err := os.Stat(filepath.Join(parent, "telegram", skill.Manifest)); err != nil {
		t.Error("not marked installed")
	}
}

func TestSymlinkedTargetsAreRefused(t *testing.T) {
	parent := t.TempDir()
	elsewhere := t.TempDir()
	os.Symlink(elsewhere, filepath.Join(parent, "telegram"))
	if _, err := skill.Install(gramux.Skill(), parent, "x", false); err == nil {
		t.Error("installed through a symlinked directory")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Error("wrote into the link target")
	}
}

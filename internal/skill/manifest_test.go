package skill

import (
	"os"
	"path/filepath"
	"testing"
)

func TestManifestRejectsNonLocalFileNames(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, Manifest), []byte(`{"skill":"telegram","files":{"../sibling":"abc"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readManifest(dir); err == nil {
		t.Fatal("accepted a path outside the skill directory")
	}
}

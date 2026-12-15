package mcpapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func saved(t *testing.T, name, mime string, data []byte) app.SavedFile {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return app.SavedFile{FileInfo: engine.FileInfo{Name: name, MimeType: mime, Size: int64(len(data))}, Path: path}
}

func TestViewShowsImagesAndText(t *testing.T) {
	res, _, _ := view(saved(t, "a.png", "image/png", []byte("\\x89PNG fake")))
	if len(res.Content) != 2 || res.Content[1].(*mcp.ImageContent).MIMEType != "image/png" {
		t.Errorf("an image: %+v", res.Content)
	}
	res, _, _ = view(saved(t, "notes.md", "application/octet-stream", []byte("# Plan\\nship it")))
	if len(res.Content) != 2 || !strings.Contains(res.Content[1].(*mcp.TextContent).Text, "ship it") {
		t.Errorf("a text file: %+v", res.Content)
	}
	res, _, _ = view(saved(t, "deck.pdf", "application/pdf", []byte("%PDF-1.4")))
	if len(res.Content) != 1 || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "saved at file.path") {
		t.Errorf("a kind that cannot be shown: %+v", res.Content)
	}
	res, _, _ = view(saved(t, "bin.txt", "text/plain", []byte{0xff, 0xfe, 0x00}))
	if len(res.Content) != 1 || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "not UTF-8") {
		t.Errorf("not text: %+v", res.Content)
	}
}

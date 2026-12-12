package mcpapi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/pdftext"
)

func TestMain(m *testing.M) {
	pdftext.Hook()
	os.Exit(m.Run())
}

func saved(t *testing.T, name, mime string, data []byte) app.SavedFile {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return app.SavedFile{FileInfo: engine.FileInfo{Name: name, MimeType: mime, Size: int64(len(data))}, Path: path}
}

func TestViewShowsImagesAndText(t *testing.T) {
	res, _, _ := view(t.Context(), saved(t, "a.png", "image/png", []byte("\\x89PNG fake")), true)
	if len(res.Content) != 2 || res.Content[1].(*mcp.ImageContent).MIMEType != "image/png" {
		t.Errorf("an image: %+v", res.Content)
	}
	res, _, _ = view(t.Context(), saved(t, "notes.md", "application/octet-stream", []byte("# Plan\\nship it")), true)
	if len(res.Content) != 2 || !strings.Contains(res.Content[1].(*mcp.TextContent).Text, "ship it") {
		t.Errorf("a text file: %+v", res.Content)
	}
	res, _, _ = view(t.Context(), saved(t, "deck.pdf", "application/pdf", tinyPDF("Hello Gramux")), true)
	if len(res.Content) != 2 || !strings.Contains(res.Content[1].(*mcp.TextContent).Text, "Hello Gramux") {
		t.Errorf("a PDF: %+v", res.Content)
	}
	res, _, _ = view(t.Context(), saved(t, "broken.pdf", "application/pdf", []byte("%PDF-1.4 not really")), true)
	if len(res.Content) != 1 || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "could not be read") {
		t.Errorf("a broken PDF: %+v", res.Content)
	}
	res, _, _ = view(t.Context(), saved(t, "bin.txt", "text/plain", []byte{0xff, 0xfe, 0x00}), true)
	if len(res.Content) != 1 || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "not UTF-8") {
		t.Errorf("not text: %+v", res.Content)
	}
}

// tinyPDF is a one-page PDF showing text in Helvetica.
func tinyPDF(text string) []byte {
	stream := "BT /F1 24 Tf 72 720 Td (" + text + ") Tj ET"
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	var b strings.Builder
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects))
	for i, o := range objects {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xref)
	return []byte(b.String())
}

func TestAPDFIsOnlySavedWhenItsTextIsNotWanted(t *testing.T) {
	file := saved(t, "deck.pdf", "application/pdf", tinyPDF("Hello Gramux"))
	res, _, _ := view(t.Context(), file, false)
	got := res.Content[0].(*mcp.TextContent).Text
	if res.IsError || len(res.Content) != 1 || !strings.Contains(got, file.Path) || !strings.Contains(got, "is off here (pdf_text") {
		t.Errorf("view: %+v", got)
	}
}

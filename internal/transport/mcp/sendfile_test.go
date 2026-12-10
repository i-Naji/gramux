package mcpapi_test

import (
	"encoding/base64"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/i-Naji/gramux/internal/app"
	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

func TestAnAgentSendsAFile(t *testing.T) {
	w := New(t)
	if slices.Contains(toolNames(t, w, AgentToken), "file_send") {
		t.Error("file_send is offered without the send scope")
	}
	s := connect(t, w, OwnerToken)
	data := make([]byte, 1<<20) // larger than a plain tool call
	out, res := call(t, s, "file_send", map[string]any{"account": "U1", "chat": "user:502",
		"data": base64.StdEncoding.EncodeToString(data), "name": "a.bin", "idempotency_key": "a"})
	if res.IsError || out["state"] != "done" || len(w.Engine.LastFile.Data) != len(data) {
		t.Fatalf("file_send: %.300s", text(res))
	}
}

func images(res *mcp.CallToolResult) []*mcp.ImageContent {
	var out []*mcp.ImageContent
	for _, c := range res.Content {
		if img, ok := c.(*mcp.ImageContent); ok {
			out = append(out, img)
		}
	}
	return out
}

// A small photo comes back as an image the model can look at, when asked.
func TestADownloadedPhotoIsShownInline(t *testing.T) {
	w := New(t)
	s := connect(t, w, OwnerToken)
	_, plain := call(t, s, "download", map[string]any{"account": "U1", "chat": "user:501", "message_id": 9})
	if plain.IsError || len(images(plain)) != 0 {
		t.Fatalf("without inline: %s, %d images", text(plain), len(images(plain)))
	}
	_, res := call(t, s, "download", map[string]any{"account": "U1", "chat": "user:501", "message_id": 9, "inline": true})
	img := images(res)
	if res.IsError || len(img) != 1 || len(img[0].Data) != 3000 || img[0].MIMEType != "image/jpeg" {
		t.Fatalf("inline: %s, %d images", text(res), len(img))
	}
	// A file that is no image is not inlined.
	_, doc := call(t, s, "download", map[string]any{"account": "U1", "chat": "user:501", "message_id": 10, "inline": true})
	if doc.IsError || len(images(doc)) != 0 {
		t.Errorf("a text file: %s, %d images", text(doc), len(images(doc)))
	}
	_ = app.MaxInlineImage
}

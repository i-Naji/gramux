package mcpapi

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/i-Naji/gramux/internal/app"
)

type previewArgs struct {
	Text   string `json:"text"`
	Format string `json:"format,omitempty" jsonschema:"markdown or html"`
}

// previewTool shows what a formatted text becomes, without sending it.
func previewTool(s *toolbox, svc *app.Service, g app.Grant) {
	if !g.Can(app.ScopeSend) {
		return
	}
	tool(s, &mcp.Tool{
		Name:        "format_preview",
		Title:       "Preview a formatted message",
		Description: "The parts and formatting send would make of a text. Sends nothing.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no()},
	}, func(ctx context.Context, in previewArgs) (any, error) {
		parts, err := svc.FormatPreview(in.Text, in.Format)
		if err != nil {
			return nil, err
		}
		return map[string]any{"parts": parts}, nil
	})
}

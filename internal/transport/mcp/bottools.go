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

type usageArgs struct {
	Account string `json:"account,omitempty"`
}

// usageTool says where the caps on the caller's writes stand.
func usageTool(s *toolbox, svc *app.Service, g app.Grant) {
	if !g.Can(app.ScopeSend) && !g.Can(app.ScopeDelete) {
		return
	}
	tool(s, &mcp.Tool{
		Name:        "usage",
		Title:       "Caps on writes",
		Description: "Where the owner's caps on this token's writes stand: messages per hour and day, new people per day, deletions per day, used and left.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: no()},
	}, func(ctx context.Context, in usageArgs) (any, error) {
		return svc.Usage(ctx, g, in.Account)
	})
}

package mcpapi

import (
	"context"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/recovery"
)

// contained answers a request whose handling panicked with an internal
// error. The SDK runs each request on a goroutine of its own, out of reach
// of the HTTP server's recovery, so the panic would end the service. The
// client hears nothing of the panic itself; the log has it.
func contained(svc *app.Service) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (res mcp.Result, err error) {
			name := method
			if call, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok {
				name += " " + call.Name
			}
			err = recovery.Do(svc.Log, name, func() (err error) {
				res, err = next(ctx, method, req)
				return err
			})
			if !errors.Is(err, recovery.ErrPanic) {
				return res, err
			}
			if method == "tools/call" {
				answer, _, _ := failed(err)
				return answer, nil
			}
			return nil, resourceError(err)
		}
	}
}

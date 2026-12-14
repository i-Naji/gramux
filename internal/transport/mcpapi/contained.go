package mcpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/recovery"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// contained answers a request whose handling panicked with an internal
// error. The SDK runs each request on a goroutine of its own, out of reach
// of the HTTP server's recovery, so the panic would end the service. The
// client hears nothing of the panic itself; the log has it.
func contained(svc *app.Service, known func(tool string) bool) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (res mcp.Result, err error) {
			name := method
			if call, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok {
				name += " " + call.Name
			}
			began := time.Now()
			err = recovery.Do(svc.Log, name, func() (err error) {
				res, err = next(ctx, method, req)
				return err
			})
			if call, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok && method == "tools/call" {
				defer observe(ctx, svc, known, call, res, err, began)
			}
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

// observe logs one line for a tool call and tells the meter. Only what is
// safe is kept: a registered tool name, an outcome code, the access's name,
// and an account the access has. Nothing of the arguments or the answer.
func observe(ctx context.Context, svc *app.Service, known func(string) bool, call *mcp.CallToolParamsRaw, res mcp.Result, err error, began time.Time) {
	tool := call.Name
	if !known(tool) {
		tool = "unknown"
	}
	outcome := "ok"
	switch answer, _ := res.(*mcp.CallToolResult); {
	case err != nil:
		outcome = app.Explain(err).Code
	case answer != nil && answer.IsError:
		outcome = "error"
		if p, ok := answer.StructuredContent.(app.Problem); ok {
			outcome = p.Code
		}
	}
	p, _ := policy.PrincipalFrom(ctx)
	var args struct {
		Account string `json:"account"`
	}
	_ = json.Unmarshal(call.Arguments, &args)
	if !slices.Contains(p.Grant.Accounts, args.Account) {
		args.Account = ""
	}
	d := time.Since(began)
	if svc.Observe != nil {
		svc.Observe(p.Grant.Tenant, args.Account, tool, outcome, d)
	}
	if svc.Log != nil {
		var id [4]byte
		_, _ = rand.Read(id[:])
		svc.Log.Info("tool call", "id", hex.EncodeToString(id[:]), "access", p.Grant.Name, "tool", tool, "outcome", outcome, "ms", d.Milliseconds())
	}
}

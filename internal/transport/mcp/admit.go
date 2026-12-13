package mcpapi

import (
	"context"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/engine"
	"github.com/i-Naji/gramux/internal/usage"
)

// requestKey carries the context of the HTTP request that a call came in. The
// SDK gives a call the values of that context and not its end.
type requestKey struct{}

// withRequest lets admit see the end of each request of a handler. It is for
// requests that are whole calls, as at /mcp.
func withRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestKey{}, r.Context())))
	})
}

// savesOnly are tools that change nothing at Telegram, though they save a file on
// the host and so are not annotated as reading. What is not whole is removed.
var savesOnly = map[string]bool{"download": true, "chat_export": true, "profile_photo_save": true}

// admit lets each request in to the service's work, as a read or as a write. A
// read ends with the request that asked for it, with its session and when the
// service stops; a write goes on, so that its outcome is on record. Each counts
// as use of its accounts until it ends, also when its request is gone.
func admit(svc *app.Service, reads func(tool string) bool, sessions *sessionLimit) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			ctx, used := usage.Again(ctx)
			defer used()
			call, isCall := req.GetParams().(*mcp.CallToolParamsRaw)
			if isCall && !reads(call.Name) && !savesOnly[call.Name] {
				ctx, end, err := svc.Work.Write(ctx)
				if err != nil {
					answer, _, _ := failed(err)
					return answer, nil
				}
				defer end()
				return next(ctx, method, req)
			}
			ctx, end, err := svc.Work.Read(ctx)
			if err != nil {
				return refused(isCall, err)
			}
			defer end()
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			if r, ok := ctx.Value(requestKey{}).(context.Context); ok {
				defer context.AfterFunc(r, cancel)()
			}
			if s, ok := req.GetSession().(*mcp.ServerSession); ok {
				if over := sessions.over(s); over != nil {
					defer context.AfterFunc(over, cancel)()
				}
			}
			res, err := next(ctx, method, req)
			if answer, ok := res.(*mcp.CallToolResult); engine.Stopped(ctx) && (err != nil || ok && answer.IsError) {
				return refused(isCall, app.ErrStopping) // whatever it failed with, this is why
			}
			return res, err
		}
	}
}

// refused is the answer to a request that was not let in or did not get far.
func refused(isCall bool, err error) (mcp.Result, error) {
	if isCall {
		answer, _, _ := failed(err)
		return answer, nil
	}
	return nil, resourceError(err)
}

package mcpapi_test

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	httpapi "github.com/i-Naji/gramux/internal/transport/admin"
	mcpapi "github.com/i-Naji/gramux/internal/transport/mcp"
	. "github.com/i-Naji/gramux/internal/transport/transporttest"
)

// What an agent says, and who it says it to, stays out of the logs, the
// status and the metrics; so does the token.
func TestNoTokenTextOrPhoneNumberReachesLogsStatusOrMetrics(t *testing.T) {
	w := New(t)
	var logs bytes.Buffer
	meter := httpapi.NewMeter(time.Now)
	w.Service.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	w.Service.Observe = meter.Call
	const secret, phone = "the owner's private words", "+989121234567"
	// A second server, with the meter, over the same service.
	srv := httptest.NewServer(httpapi.New(w.Service, w.Grants, mcpapi.New(w.Service), w.DB, meter))
	defer srv.Close()
	w.Server = srv
	s := connect(t, w, OwnerToken)
	call(t, s, "send", map[string]any{"account": "U1", "chat": "user:502", "text": secret + " " + phone, "idempotency_key": "k"})
	call(t, s, "chats", map[string]any{"account": "U1"})
	for _, token := range []string{"wrong-token-123", OwnerToken} {
		req, _ := http.NewRequest("GET", srv.URL+"/admin/status", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if token == OwnerToken && (res.StatusCode != 200 || !strings.Contains(string(body), `"U1"`) || strings.Contains(string(body), "U2")) {
			t.Fatalf("status for the owner: %d %s", res.StatusCode, body)
		}
		logs.Write(body)
	}
	rec := httptest.NewRecorder()
	meter.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	out := logs.String() + rec.Body.String()
	for _, private := range []string{secret, phone, OwnerToken, "wrong-token-123", Credential(OwnerToken)} {
		if strings.Contains(out, private) {
			t.Errorf("%q is in the logs, status or metrics", private)
		}
	}
	for _, want := range []string{`tool="send"`, `outcome="ok"`, "tool call", "access=owner"} {
		if !strings.Contains(out, want) {
			t.Errorf("%q is missing from\n%s", want, out)
		}
	}
}

package app_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/approval"
	"github.com/i-Naji/gramux/internal/jobs"
	"github.com/i-Naji/gramux/internal/policy"
)

// What waits for an access goes with it. That nobody can say whether the
// access still stands is no reason.
func TestWhatWaitsIsEndedWithItsAccess(t *testing.T) {
	w, f, g := approvalWorld(t)
	res, err := w.svc.ChatSend(w.as(g), g, "U1", "user:502", app.ChatSendRequest{Text: "the deal is off", IdempotencyKey: "a1"})
	if err != nil || res.State != app.PendingApproval {
		t.Fatalf("%+v %v", res, err)
	}
	job, _, err := w.svc.Start(w.as(owner), owner, w.base())
	if err != nil {
		t.Fatal(err)
	}
	state := func() (string, string) {
		r, err := w.svc.Approvals.Get(ctx, res.ApprovalID)
		if err != nil {
			t.Fatal(err)
		}
		return r.State, w.status(owner, job.ID).State
	}
	if a, j, err := w.svc.EndLeftBehind(ctx); a != 0 || j != 0 || err != nil {
		t.Errorf("with both accesses standing: %d %d %v", a, j, err)
	}
	for n := 1; n <= 2; n++ {
		w.auth.fail(n, errors.New("disk full"))
		if a, j, err := w.svc.EndLeftBehind(ctx); a != 0 || j != 0 || err == nil {
			t.Errorf("question %d unanswered: %d %d %v", n, a, j, err)
		}
	}
	if a, j := state(); a != approval.Pending || j != jobs.Queued {
		t.Fatalf("after the faults: %s %s", a, j)
	}
	w.auth.revoke("t:" + policy.GrantDigest(g))
	w.auth.revoke("t:" + policy.GrantDigest(owner))
	if a, j, err := w.svc.EndLeftBehind(ctx); a != 1 || j != 1 || err != nil {
		t.Errorf("with both gone: %d %d %v", a, j, err)
	}
	w.as(owner) // only to look
	if a, j := state(); a != approval.Failed || j != jobs.Failed || !strings.Contains(f.editText, "Nothing was done") {
		t.Errorf("%s %s, the card %q", a, j, f.editText)
	}
}

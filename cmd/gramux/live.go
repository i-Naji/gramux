package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/access"
	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
	"github.com/i-Naji/gramux/internal/filelock"
)

// anyOwner reads the token of an owner's access in the configuration from the
// tokens directory, or returns "".
func anyOwner(path string, tokens []config.Token) string {
	for _, t := range tokens {
		if !access.IsOwner(t) {
			continue
		}
		if st, file, _ := configfile.CheckToken(path, t.Name, t.SHA256); st == configfile.TokenMatches {
			if tok, err := configfile.ReadToken(file); err == nil {
				return tok
			}
		}
	}
	return ""
}

// takeEffect has a running service read its accesses again, with the token of
// an owner that it knows, and says whether the change counts now. It returns
// false when a service of this configuration goes on with the old accesses.
func (c *cli) takeEffect(ctx context.Context, file, listen, owner string) bool {
	base := diag.BaseURL(listen)
	if !c.running(listen) {
		fmt.Fprintf(c.out, "\nNo service answers at %s. It takes the change when it starts. If one is running elsewhere or is busy, the old access still works there until it restarts.\n", base)
		return true
	}
	r, err := reloadAt(ctx, base, owner)
	if err == nil && !sameFile(r.File, file) {
		fmt.Fprintf(c.out, "\nSaved, but the service at %s serves another configuration, %s, so nothing changed there. A service of this one takes the change when it starts.\n", base, r.File)
		return true
	}
	if err != nil {
		fmt.Fprintf(c.out, "\nSaved, but the service at %s still uses the old permissions (%v). %s to apply them.\n", base, err, c.restartHow(file))
		return false
	}
	fmt.Fprintf(c.out, "\nThe change takes effect now, in the service at %s.\n", base)
	if r.Clients+r.Sessions+r.Approvals+r.Jobs > 0 {
		fmt.Fprintf(c.out, "Ended with the old access: %s, %s, %s, %s.\n", counted(r.Clients, "remote client"), counted(r.Sessions, "open session"), counted(r.Approvals, "waiting approval"), counted(r.Jobs, "research job"))
	}
	if r.Problem != "" {
		fmt.Fprintf(c.out, "Look at its log: %s.\n", r.Problem)
	}
	if len(r.Restart) > 0 {
		fmt.Fprintf(c.out, "%s for what else changed in the file: %s.\n", c.restartHow(file), strings.Join(r.Restart, ", "))
	}
	return true
}

func reloadAt(ctx context.Context, base, owner string) (app.Reloaded, error) {
	var out app.Reloaded
	if err := tellService(ctx, base+"/admin/reload", owner, nil, &out); err != nil {
		return out, err
	}
	if out.File == "" {
		return out, errors.New("its answer is not that of a reload")
	}
	return out, nil
}

// tellService makes an owner's request to the running service.
func tellService(ctx context.Context, url, owner string, body, answer any) error {
	if owner == "" {
		return errors.New("there is no token of an owner access here to tell it with")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+owner)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		var failed struct {
			Error struct{ Message string } `json:"error"`
		}
		if json.Unmarshal(raw, &failed) != nil || failed.Error.Message == "" {
			return fmt.Errorf("it answered %d", res.StatusCode)
		}
		return fmt.Errorf("it answered %d: %s", res.StatusCode, failed.Error.Message)
	}
	return json.Unmarshal(raw, answer)
}

// serverOf is the process that has a database, or 0. It goes by the lock: the
// number in a lock file that nobody holds can be anyone's by now.
func serverOf(database string) int {
	err := filelock.CheckBeside(database)
	var used *filelock.InUse
	if errors.As(err, &used) {
		return used.PID
	}
	return 0
}

func sameFile(a, b string) bool {
	if abs, err := filepath.Abs(b); err == nil && abs == a {
		return true
	}
	x, err1 := os.Stat(a)
	y, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(x, y)
}

package main

import (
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
// an owner that it knows, and says whether the change counts now.
func (c *cli) takeEffect(ctx context.Context, file, listen, owner string) {
	if !c.running(listen) {
		return
	}
	base := diag.BaseURL(listen)
	r, err := reloadAt(ctx, base, owner)
	if err == nil && !sameFile(r.File, file) {
		err = fmt.Errorf("it serves another configuration, %s", r.File)
	}
	if err != nil {
		fmt.Fprintf(c.out, "\nThe change does not count yet: the service at %s still has the accesses as they were (%v). Send it SIGHUP, or restart gramux serve.\n", base, err)
		return
	}
	fmt.Fprintf(c.out, "\nThe change takes effect now, in the service at %s.\n", base)
	if r.Sessions+r.Approvals+r.Jobs > 0 {
		fmt.Fprintf(c.out, "Ended with the old access: %s, %s, %s.\n", counted(r.Sessions, "open session"), counted(r.Approvals, "waiting approval"), counted(r.Jobs, "research job"))
	}
	if r.Problem != "" {
		fmt.Fprintf(c.out, "Look at its log: %s.\n", r.Problem)
	}
	if len(r.Restart) > 0 {
		fmt.Fprintf(c.out, "Restart gramux serve for what else changed in the file: %s.\n", strings.Join(r.Restart, ", "))
	}
}

func reloadAt(ctx context.Context, base, owner string) (app.Reloaded, error) {
	var out app.Reloaded
	if owner == "" {
		return out, errors.New("there is no token of an owner access here to tell it with")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/admin/reload", nil)
	if err != nil {
		return out, err
	}
	req.Header.Set("Authorization", "Bearer "+owner)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return out, err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return out, err
	}
	if res.StatusCode != http.StatusOK {
		var failed struct {
			Error struct{ Message string } `json:"error"`
		}
		if json.Unmarshal(raw, &failed) != nil || failed.Error.Message == "" {
			return out, fmt.Errorf("it answered %d", res.StatusCode)
		}
		return out, fmt.Errorf("it answered %d: %s", res.StatusCode, failed.Error.Message)
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.File == "" {
		return out, errors.New("its answer is not that of a reload")
	}
	return out, nil
}

func sameFile(a, b string) bool {
	if abs, err := filepath.Abs(b); err == nil && abs == a {
		return true
	}
	x, err1 := os.Stat(a)
	y, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(x, y)
}

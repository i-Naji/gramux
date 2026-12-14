package main

import (
	"context"
	"fmt"
	"time"

	"github.com/i-Naji/gramux/internal/diag"
)

// healthCmd asks the running service whether it is ready, for a container's
// health check or a supervisor. It prints one line and fails unless /readyz
// answers 200.
func (c *cli) healthCmd(ctx context.Context, args []string) error {
	fs := c.flags("health", c.out)
	path := fs.String("config", "", "configuration file, for the address to ask")
	addr := fs.String("addr", "", "address of the service, instead of the configuration's `listen`")
	wait := fs.Duration("timeout", 3*time.Second, "how long to wait for the answer")
	if done, err := parse(fs, args); done {
		return err
	}
	listen := *addr
	if listen == "" {
		cfg, _, err := c.loadConfig(*path)
		if err != nil {
			return err
		}
		listen = cfg.Listen
	}
	r := diag.Probe(ctx, diag.BaseURL(listen), "/readyz", *wait)
	if r.Status != diag.OK {
		return fmt.Errorf("not ready: %s", r.Detail)
	}
	fmt.Fprintln(c.out, "ready")
	return nil
}

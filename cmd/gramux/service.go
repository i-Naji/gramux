package main

import (
	"context"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/i-Naji/gramux/internal/config"
	"github.com/i-Naji/gramux/internal/configfile"
	"github.com/i-Naji/gramux/internal/diag"
)

// serviceName is the name of the unit (systemd) and the label (launchd).
const serviceName = "gramux"

// servicePlan is what the service manager runs: gramux serve with one config.
type servicePlan struct {
	Exe      string // absolute path of the gramux binary
	Config   string // absolute path of the configuration file
	APIID    string // TELEGRAM_API_ID, a number and not secret
	HashFile string // private file holding TELEGRAM_API_HASH
	LogFile  string // where gramux serve writes its log, if the manager keeps none
}

// unitMark is in every unit that gramux writes. One without it is somebody
// else's, and stays as it is.
const unitMark = "Written by gramux service install"

// args is the command line the service runs.
func (p servicePlan) args() []string {
	args := []string{"serve", "--config", p.Config}
	if p.LogFile != "" {
		args = append(args, "--log-file", p.LogFile)
	}
	return args
}

// renderLaunchd is a LaunchAgent for the current user. It follows
// deploy/com.gramux.plist, but holds no secret: the hash is read from HashFile.
func renderLaunchd(label string, p servicePlan) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<!-- ` + unitMark + `. Change it there, not by hand. -->
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + xmlText(label) + `</string>
	<key>ProgramArguments</key>
	<array>
`)
	for _, a := range append([]string{p.Exe}, p.args()...) {
		b.WriteString("\t\t<string>" + xmlText(a) + "</string>\n")
	}
	b.WriteString("\t</array>\n")
	if p.APIID != "" || p.HashFile != "" {
		b.WriteString("\t<key>EnvironmentVariables</key>\n\t<dict>\n")
		if p.APIID != "" {
			b.WriteString("\t\t<key>TELEGRAM_API_ID</key>\n\t\t<string>" + xmlText(p.APIID) + "</string>\n")
		}
		if p.HashFile != "" {
			b.WriteString("\t\t<key>TELEGRAM_API_HASH_FILE</key>\n\t\t<string>" + xmlText(p.HashFile) + "</string>\n")
		}
		b.WriteString("\t</dict>\n")
	}
	b.WriteString(`	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ThrottleInterval</key>
	<integer>10</integer>
	<key>ExitTimeOut</key>
	<integer>20</integer>
	<key>ProcessType</key>
	<string>Background</string>
</dict>
</plist>
`)
	return []byte(b.String())
}

// renderSystemd is a user unit, following deploy/gramux.service. It runs at the
// user manager's default target, which the system target would not reach.
func renderSystemd(p servicePlan) []byte {
	cmd := []string{p.Exe}
	cmd = append(cmd, p.args()...)
	quoted := make([]string, len(cmd))
	for i, a := range cmd {
		quoted[i] = systemdQuote(a)
	}
	env := ""
	if p.APIID != "" {
		env += "Environment=" + systemdEnv("TELEGRAM_API_ID="+p.APIID) + "\n"
	}
	if p.HashFile != "" {
		env += "Environment=" + systemdEnv("TELEGRAM_API_HASH_FILE="+p.HashFile) + "\n"
	}
	return []byte(`# ` + unitMark + `. Change it there, not by hand.
[Unit]
Description=Gramux, Telegram accounts for AI agents over MCP
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=` + strings.Join(quoted, " ") + `
` + env + `UMask=0077
Restart=on-failure
RestartSec=5
TimeoutStopSec=20

[Install]
WantedBy=default.target
`)
}

// systemdQuote wraps s in double quotes for a unit file, escaping what systemd
// would otherwise expand: backslash, quote, dollar and percent.
func systemdQuote(s string) string { return strings.ReplaceAll(systemdEnv(s), `$`, `$$`) }

// systemdEnv quotes an Environment= setting, where a dollar is only a dollar.
func systemdEnv(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`)
	return `"` + r.Replace(s) + `"`
}

// xmlText escapes s for an XML element.
func xmlText(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// serviceCmd is gramux service install|uninstall|start|stop|restart|status.
// The service is a user service: it runs as you, at login.
func (c *cli) serviceCmd(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(c.out, help["service"])
		return nil
	}
	sub, rest := args[0], args[1:]
	m, err := c.serviceManager()
	if err != nil {
		return err
	}
	switch sub {
	case "install":
		return c.serviceInstall(ctx, m, rest)
	case "uninstall":
		if err := noArgs(c, "service uninstall", rest); err != nil {
			return err
		}
		if err := c.ownService(ctx, m); err != nil {
			return err
		}
		if err := m.unload(ctx, c); err != nil {
			return fmt.Errorf("stop the service: %w", err)
		}
		unit, err := m.path()
		if err != nil {
			return err
		}
		if err := os.Remove(unit); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := m.forget(ctx, c); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "uninstalled %s (removed %s)\n", serviceName, unit)
		return nil
	case "start", "stop", "restart", "status":
		if err := noArgs(c, "service "+sub, rest); err != nil {
			return err
		}
		if sub != "status" {
			if err := c.ownService(ctx, m); err != nil {
				return err
			}
		}
		return m.control(ctx, c, sub)
	}
	return fmt.Errorf("service %s: unknown; use install, uninstall, start, stop, restart or status", sub)
}

// serviceManager is the per-OS writer of the unit file and the commands that drive it.
type serviceManager interface {
	// path is where the unit file is written.
	path() (string, error)
	// render is the unit file for a plan.
	render(servicePlan) []byte
	// names is how a unit file writes the configuration it is for.
	names(config string) string
	// conflict is an error if another program's service has the name.
	conflict(ctx context.Context, c *cli) error
	// running reports whether the service is started.
	running(ctx context.Context, c *cli) bool
	// load installs the unit file into the service manager and starts it.
	load(ctx context.Context, c *cli, file string) error
	// unload stops the service, waits until it is gone and removes it from
	// the manager. One that is not there is no error.
	unload(ctx context.Context, c *cli) error
	// forget tells the manager that the unit file was deleted.
	forget(ctx context.Context, c *cli) error
	// control runs start, stop, restart or status.
	control(ctx context.Context, c *cli, action string) error
	// logPath is where the service's output goes, if the manager has a file.
	logPath() string
	// logHint says where the output goes.
	logHint() string
}

func (c *cli) serviceManager() (serviceManager, error) {
	if c.services != nil {
		return c.services()
	}
	switch runtime.GOOS {
	case "darwin":
		return launchdManager{}, nil
	case "linux":
		return systemdManager{}, nil
	case "windows":
		return taskManager{}, nil
	}
	return nil, fmt.Errorf("gramux service is not available on %s; run gramux serve yourself", runtime.GOOS)
}

func (c *cli) serviceInstall(ctx context.Context, m serviceManager, args []string) error {
	fs := flag.NewFlagSet("service install", flag.ContinueOnError)
	fs.SetOutput(c.errOut)
	path := fs.String("config", "", "configuration file (default: the one gramux serve uses)")
	if done, err := parse(fs, args); done {
		return err
	}
	cfg, file, err := c.loadConfig(*path)
	if err != nil {
		return err
	}
	_, err = c.installService(ctx, m, cfg, file)
	return err
}

// installService writes the unit for cfg, starts it and waits until it answers.
// It returns the service's base address.
func (c *cli) installService(ctx context.Context, m serviceManager, cfg *config.Config, file string) (string, error) {
	file, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	if err := c.ownService(ctx, m); err != nil {
		return "", err
	}
	plan := servicePlan{Config: file, LogFile: m.logPath()}
	undoHash := func() error { return nil }
	if cfg.Engine == config.EngineGotd {
		creds, err := apiCredentials(cfg, c.getenv)
		if err != nil {
			return "", err
		}
		if creds.ID == 0 {
			return "", errNoAPI
		}
		// From the configuration the service reads the ID itself, so a later
		// change there counts; only one given in the terminal goes in the unit.
		if creds.ID != cfg.APIID {
			plan.APIID = strconv.Itoa(creds.ID)
		}
		// The same goes for the file of the hash.
		hashFile := cfg.APIHashFile
		if named := c.getenv("TELEGRAM_API_HASH_FILE"); named != "" {
			if hashFile, err = filepath.Abs(named); err != nil {
				return "", err
			}
			plan.HashFile = hashFile
		}
		if undoHash, err = c.ensureHashFile(hashFile); err != nil {
			return "", err
		}
	}
	undoHash = sync.OnceValue(undoHash)
	base, err := c.replaceService(ctx, m, plan, cfg.Listen, undoHash)
	if err != nil {
		return "", errors.Join(err, undoHash())
	}
	return base, nil
}

// replaceService puts the service of a plan in the place of the one that is
// installed, and that one back if it does not come up. undoHash puts back the
// API hash that the previous service starts with.
func (c *cli) replaceService(ctx context.Context, m serviceManager, plan servicePlan, listen string, undoHash func() error) (string, error) {
	var err error
	if plan.Exe, err = c.exe(); err != nil {
		return "", err
	}
	if plan.Exe, err = filepath.Abs(plan.Exe); err != nil {
		return "", err
	}
	unit, err := m.path()
	if err != nil {
		return "", err
	}
	base := diag.BaseURL(listen)
	// A reinstall replaces the running service, so it goes first. Then the
	// listen address must be free: a hand-started gramux serve would clash.
	// If the new one fails, the old one comes back.
	old, hadOld := []byte(nil), false
	if raw, err := os.ReadFile(unit); err == nil {
		old, hadOld = raw, true
	}
	wasRunning := hadOld && m.running(ctx, c)
	restore := func(cause error) error {
		// Ctrl-C ends the wait for the new service, not the way back.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		if err := m.unload(ctx, c); err != nil {
			return errors.Join(cause, fmt.Errorf("stop the new service: %w; its unit is %s", err, unit))
		}
		if !hadOld {
			if err := os.Remove(unit); err != nil && !errors.Is(err, os.ErrNotExist) {
				return errors.Join(cause, err)
			}
			return errors.Join(cause, m.forget(ctx, c))
		}
		if err := undoHash(); err != nil {
			return errors.Join(cause, fmt.Errorf("put back the API hash: %w", err))
		}
		if err := os.WriteFile(unit, old, 0o644); err != nil {
			return errors.Join(cause, fmt.Errorf("put back the previous service: %w", err))
		}
		if err := m.load(ctx, c, unit); err != nil {
			return errors.Join(cause, fmt.Errorf("start the previous service again: %w", err))
		}
		if !wasRunning {
			if err := m.control(ctx, c, "stop"); err != nil {
				return errors.Join(cause, fmt.Errorf("stop the previous service again: %w", err))
			}
			return fmt.Errorf("%w; the previous service is back, stopped as it was", cause)
		}
		// One of another configuration may answer elsewhere.
		if strings.Contains(string(old), m.names(plan.Config)) {
			if err := waitReady(ctx, base, serviceReadyWait); err != nil {
				return fmt.Errorf("%w; the previous service was started again, but it does not answer either", cause)
			}
		}
		return fmt.Errorf("%w; the previous service runs again", cause)
	}
	if err := m.unload(ctx, c); err != nil {
		err = fmt.Errorf("stop the installed service: %w", err)
		if wasRunning && ctx.Err() != nil {
			return "", restore(err)
		}
		return "", err
	}
	if conn, err := net.DialTimeout("tcp", listen, time.Second); err == nil {
		_ = conn.Close()
		return "", restore(fmt.Errorf("a service already answers at %s; stop the gramux serve that runs it first (Ctrl-C in its terminal), then install again", listen))
	}
	if err := os.MkdirAll(filepath.Dir(unit), 0o755); err != nil {
		return "", restore(err)
	}
	if err := os.WriteFile(unit, m.render(plan), 0o644); err != nil {
		return "", restore(err)
	}
	if err := m.load(ctx, c, unit); err != nil {
		return "", restore(err)
	}
	if err := waitReady(ctx, base, serviceReadyWait); err != nil {
		return "", restore(fmt.Errorf("the new service does not answer at %s (%v); its log is %s", base, err, m.logHint()))
	}
	fmt.Fprintf(c.out, "installed %s: it runs now and at every login\n  config: %s\n  unit:   %s\n  logs:   %s\n", serviceName, plan.Config, unit, m.logHint())
	fmt.Fprintf(c.out, "  ready:  %s answers\n", base)
	return base, nil
}

// serviceReadyWait is how long an installed service has to answer.
var serviceReadyWait = 30 * time.Second

// waitReady asks /readyz until it answers 200 or wait has passed.
func waitReady(ctx context.Context, base string, wait time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for {
		r := diag.Probe(ctx, base, "/readyz", time.Second)
		if r.Status == diag.OK {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New(r.Detail)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// ownService is an error if what has the service's name was not made by gramux
// service install: a unit written by hand is not for this command to replace.
func (c *cli) ownService(ctx context.Context, m serviceManager) error {
	unit, err := m.path()
	if err != nil {
		return err
	}
	switch raw, err := os.ReadFile(unit); {
	case err == nil && !strings.Contains(string(raw), unitMark):
		return fmt.Errorf("%s was not written by gramux service install, so it stays as it is; stop that service and move the file away first", unit)
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return err
	}
	return m.conflict(ctx, c)
}

// isInstalled reports whether the installed service is the one of a
// configuration.
func (c *cli) isInstalled(file string) bool {
	m, err := c.serviceManager()
	if err != nil {
		return false
	}
	unit, err := m.path()
	if err != nil {
		return false
	}
	raw, err := os.ReadFile(unit)
	if err != nil {
		return false
	}
	if file, err = filepath.Abs(file); err != nil {
		return false
	}
	return strings.Contains(string(raw), m.names(file))
}

// ensureHashFile keeps the API hash in a private file. TELEGRAM_API_HASH in
// the terminal writes it, also over an older one; the new file is private
// before the hash is in it. undo puts back what was there.
func (c *cli) ensureHashFile(path string) (undo func() error, err error) {
	undo = func() error { return nil }
	hash := strings.TrimSpace(c.getenv("TELEGRAM_API_HASH"))
	old, missing := os.ReadFile(path)
	if hash == "" {
		if errors.Is(missing, os.ErrNotExist) {
			return undo, fmt.Errorf("no API hash at %s; run gramux setup to save it, or set TELEGRAM_API_HASH in this terminal once and run service install again", path)
		}
		_, err := readAPIHash(path)
		return undo, err
	}
	if err := checkAPIHash(hash); err != nil {
		return undo, fmt.Errorf("TELEGRAM_API_HASH: %w", err)
	}
	if have, err := readAPIHash(path); err == nil && have == hash {
		return undo, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return undo, err
	}
	if err := configfile.WriteAtomic(path, []byte(hash+"\n"), 0o600); err != nil {
		return undo, err
	}
	if missing != nil {
		fmt.Fprintf(c.out, "wrote the API hash to %s (owner only)\n", path)
		return func() error { return os.Remove(path) }, nil
	}
	fmt.Fprintf(c.out, "replaced the API hash in %s\n", path)
	return func() error { return configfile.WriteAtomic(path, old, 0o600) }, nil
}

// or is v, or def for an empty one.
func or(v, def string) string {
	if v != "" {
		return v
	}
	return def
}

func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

// runService runs an external service command and returns its output.
func (c *cli) runService(ctx context.Context, path string, args ...string) (string, error) {
	out, errOut, code, err := c.runner.Run(ctx, path, args)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return string(out), fmt.Errorf("%s %s: exit %d: %s", filepath.Base(path), strings.Join(args, " "), code, strings.TrimSpace(string(errOut)))
	}
	return string(out), nil
}

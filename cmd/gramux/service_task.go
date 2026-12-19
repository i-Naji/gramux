package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

// taskManager runs gramux at logon through Windows Task Scheduler, as your user.
// It needs no admin rights. The "unit" is a launcher script that sets the
// environment and runs gramux serve; the task XML sits beside it. task and dir
// are set in tests.
type taskManager struct{ task, dir string }

const (
	taskXML    = "gramux-task.xml"
	taskLaunch = "run-gramux.cmd"
	// taskAbout is in the task itself and tells it from another of its name.
	taskAbout = "Gramux, Telegram accounts for AI agents over MCP"
)

func (m taskManager) name() string { return or(m.task, serviceName) }

func (m taskManager) folder() string { return or(m.dir, dataDir()) }

// dataDir is %LOCALAPPDATA%\gramux, the per-user place for the launcher and log.
func dataDir() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = filepath.Join(homeDir(), "AppData", "Local")
	}
	return filepath.Join(base, serviceName)
}

func (m taskManager) path() (string, error) { return filepath.Join(m.folder(), taskLaunch), nil }

func (m taskManager) logPath() string { return filepath.Join(m.folder(), serviceName+".log") }

func (taskManager) names(config string) string { return `serve --config "` + batch(config) + `"` }

// batch escapes a value for a batch file, where a percent sign is doubled.
func batch(s string) string { return strings.ReplaceAll(s, "%", "%%") }

// minuteNow sets a variable to the minutes since year 1.
func minuteNow(v string) string {
	return "set " + v + "=0\r\n" +
		`for /f %%T in ('powershell.exe -NoProfile -NonInteractive -Command "[int64]([datetime]::UtcNow.Ticks / 600000000)"') do set ` + v + "=%%T\r\n"
}

// render is the launcher script. Percent signs are doubled, as batch files need.
func (m taskManager) render(p servicePlan) []byte {
	bat := batch
	var b strings.Builder
	b.WriteString("@echo off\r\n")
	b.WriteString("rem " + unitMark + ". Change it there, not by hand.\r\n")
	b.WriteString("rem The paths below are in UTF-8.\r\n")
	b.WriteString("chcp 65001 >nul\r\n")
	if p.APIID != "" {
		b.WriteString(`set "TELEGRAM_API_ID=` + bat(p.APIID) + `"` + "\r\n")
	}
	if p.HashFile != "" {
		b.WriteString(`set "TELEGRAM_API_HASH_FILE=` + bat(p.HashFile) + `"` + "\r\n")
	}
	// The launcher restarts gramux itself after an error or a kill, about five
	// seconds later, and gives up after ten failures in a row so a permanent
	// error (such as an unreadable database) does not loop forever. One that ran
	// for ten minutes was well, and the count begins again. A clean exit (code
	// 0) ends it. gramux keeps its log itself; what it says before that is in a
	// file that begins anew each time. Task Scheduler's own restart setting does
	// not cover a process that exits after it has started.
	b.WriteString("set RETRIES=0\r\n")
	b.WriteString(":again\r\n")
	b.WriteString(minuteNow("STARTED"))
	b.WriteString(`"` + bat(p.Exe) + `" ` + m.names(p.Config) + ` --log-file "` + bat(p.LogFile) + `" > "` + bat(p.LogFile) + `.start" 2>&1` + "\r\n")
	b.WriteString("if %ERRORLEVEL% EQU 0 exit /b 0\r\n")
	b.WriteString(minuteNow("ENDED"))
	b.WriteString("set /a UP=ENDED-STARTED\r\n")
	b.WriteString("if %STARTED% GTR 0 if %UP% GEQ 10 set RETRIES=0\r\n")
	b.WriteString("set /a RETRIES+=1\r\n")
	b.WriteString("if %RETRIES% GEQ 10 (\r\n")
	b.WriteString("  echo gramux failed ten times in a row and stopped; fix the error in the log, then run gramux service restart >> \"" + bat(p.LogFile) + "\"\r\n")
	b.WriteString("  exit /b 1\r\n")
	b.WriteString(")\r\n")
	b.WriteString("rem Failed or was killed: wait about five seconds, then start it again.\r\n")
	b.WriteString("ping -n 6 127.0.0.1 >nul\r\n")
	b.WriteString("goto again\r\n")
	return []byte(b.String())
}

// renderTask is the task definition: at logon of user, run the launcher, which
// sees to restarts itself.
func renderTask(launcher, userName string) []byte {
	esc := func(s string) string {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	return []byte(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>` + taskAbout + `</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <UserId>` + esc(userName) + `</UserId>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>` + esc(userName) + `</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>LeastPrivilege</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>cmd.exe</Command>
      <Arguments>/c "` + esc(launcher) + `"</Arguments>
    </Exec>
  </Actions>
</Task>
`)
}

// utf16LE encodes text the way schtasks expects a task file: UTF-16 with a byte-order mark.
func utf16LE(s string) []byte {
	var b bytes.Buffer
	b.Write([]byte{0xFF, 0xFE})
	for _, u := range utf16.Encode([]rune(s)) {
		b.WriteByte(byte(u))
		b.WriteByte(byte(u >> 8))
	}
	return b.Bytes()
}

func (taskManager) schtasks(ctx context.Context, c *cli, args ...string) (string, error) {
	path, err := c.runner.LookPath("schtasks")
	if err != nil {
		return "", fmt.Errorf("schtasks not found: %w", err)
	}
	return c.runService(ctx, path, args...)
}

func psQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// killRunning stops the launcher and the gramux serve it started, and waits
// until they are gone. A gramux that somebody runs by hand is not touched, also
// with the same configuration: the service's is the launcher's child, or, once
// the launcher is gone, the one that writes the service's log. Ending the task
// alone leaves the child running, and the launcher would restart a child killed
// first, so the launcher goes first.
func (m taskManager) killRunning(ctx context.Context, c *cli, launcher string) error {
	ps, err := c.runner.LookPath("powershell.exe")
	if err != nil {
		return fmt.Errorf("powershell not found: %w", err)
	}
	out, err := c.runService(ctx, ps, "-NoProfile", "-NonInteractive", "-Command", killScript(launcher, m.logPath()))
	if err != nil {
		return err
	}
	if left := strings.TrimSpace(out); left != "" {
		return fmt.Errorf("could not stop %s", left)
	}
	return nil
}

// killScript prints what it could not stop. Windows gives the number of a
// process that ended to a new one, so a child is only one that is younger than
// its parent. A process that ended may stay listed while somebody holds it open,
// so its own handle tells whether it did. The console host ends by itself.
func killScript(launcher, log string) string {
	return "$procs = @(Get-CimInstance Win32_Process | Where-Object { $_.ProcessId -ne $PID }); " +
		"$first = @($procs | Where-Object { $_.Name -eq 'cmd.exe' -and $_.CommandLine -and $_.CommandLine.Contains(" + psQuote(`/c "`+launcher+`"`) + ") }); " +
		"$then = @($procs | Where-Object { $p = $_; $first.ProcessId -notcontains $p.ProcessId -and $p.Name -ne 'conhost.exe' -and (" +
		"@($first | Where-Object { $_.ProcessId -eq $p.ParentProcessId -and $_.CreationDate -le $p.CreationDate }).Count -gt 0 -or " +
		"($p.CommandLine -and $p.CommandLine.Contains(' serve ') -and $p.CommandLine.Contains(" + psQuote(`--log-file "`+log+`"`) + "))) }); " +
		"foreach ($p in ($first + $then)) { " +
		"$h = Get-Process -Id $p.ProcessId -ErrorAction SilentlyContinue; if (-not $h) { continue }; " +
		"try { $null = $h.Handle; if (-not $h.HasExited) { $h.Kill() } } catch { }; " +
		"$gone = $false; try { $gone = $h.WaitForExit(10000) } catch { }; " +
		"if (-not $gone -and (Get-Process -Id $p.ProcessId -ErrorAction SilentlyContinue)) { \"$($p.Name) (process $($p.ProcessId))\" } }"
}

// running asks PowerShell: what schtasks says is in the language of the system.
func (m taskManager) running(ctx context.Context, c *cli) bool {
	ps, err := c.runner.LookPath("powershell.exe")
	if err != nil {
		return false
	}
	out, err := c.runService(ctx, ps, "-NoProfile", "-NonInteractive", "-Command", "(Get-ScheduledTask -TaskName "+psQuote(m.name())+").State")
	return err == nil && strings.TrimSpace(out) == "Running"
}

func (m taskManager) conflict(ctx context.Context, c *cli) error {
	out, err := m.schtasks(ctx, c, "/Query", "/TN", m.name(), "/XML")
	if err != nil || strings.Contains(out, taskAbout) {
		return nil
	}
	return fmt.Errorf("the Task Scheduler has another task called %s; delete or rename that one first", m.name())
}

func (taskManager) forget(context.Context, *cli) error { return nil }

func (m taskManager) registered(ctx context.Context, c *cli) bool {
	_, err := m.schtasks(ctx, c, "/Query", "/TN", m.name())
	return err == nil
}

// load writes the task XML beside the launcher, registers it, and starts it now.
func (m taskManager) load(ctx context.Context, c *cli, launcher string) error {
	who, err := user.Current()
	if err != nil {
		return err
	}
	xmlPath := filepath.Join(filepath.Dir(launcher), taskXML)
	if err := os.WriteFile(xmlPath, utf16LE(string(renderTask(launcher, who.Username))), 0o600); err != nil {
		return err
	}
	if _, err := m.schtasks(ctx, c, "/Create", "/TN", m.name(), "/XML", xmlPath, "/F"); err != nil {
		return err
	}
	_, err = m.schtasks(ctx, c, "/Run", "/TN", m.name())
	return err
}

func (m taskManager) unload(ctx context.Context, c *cli) error {
	if path, err := m.path(); err == nil {
		// Also without the launcher's file: what it started may still run.
		if err := m.killRunning(ctx, c, path); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err // a cancelled command looks like a task that is not there
	}
	if m.registered(ctx, c) {
		_, _ = m.schtasks(ctx, c, "/End", "/TN", m.name()) // not running is fine
		if _, err := m.schtasks(ctx, c, "/Delete", "/TN", m.name(), "/F"); err != nil {
			return err
		}
	}
	if path, err := m.path(); err == nil {
		_ = os.Remove(filepath.Join(filepath.Dir(path), taskXML))
	}
	return nil
}

// stopRunning ends the launcher and its gramux serve, if they run.
func (m taskManager) stopRunning(ctx context.Context, c *cli) error {
	path, err := m.path()
	if err != nil {
		return err
	}
	if err := m.killRunning(ctx, c, path); err != nil {
		return err
	}
	_, _ = m.schtasks(ctx, c, "/End", "/TN", m.name())
	return nil
}

func (m taskManager) control(ctx context.Context, c *cli, action string) error {
	if action == "status" {
		out, err := m.schtasks(ctx, c, "/Query", "/TN", m.name(), "/V", "/FO", "LIST")
		if err != nil {
			fmt.Fprintf(c.out, "%s is not installed (install it with gramux service install)\n", serviceName)
			return errQuiet
		}
		fmt.Fprint(c.out, out)
		if !m.running(ctx, c) {
			fmt.Fprintf(c.out, "%s is not running (start it with gramux service start)\n", m.name())
			return errQuiet
		}
		return nil
	}
	if !m.registered(ctx, c) {
		return errors.New("not installed; run gramux service install")
	}
	switch action {
	case "start", "restart":
		if action == "restart" {
			if err := m.stopRunning(ctx, c); err != nil {
				return err
			}
		}
		if _, err := m.schtasks(ctx, c, "/Change", "/TN", m.name(), "/ENABLE"); err != nil {
			return err
		}
		_, err := m.schtasks(ctx, c, "/Run", "/TN", m.name())
		return err
	case "stop":
		// Stop it and disable the task, so it does not come back at the next logon.
		if err := m.stopRunning(ctx, c); err != nil {
			return err
		}
		_, err := m.schtasks(ctx, c, "/Change", "/TN", m.name(), "/DISABLE")
		return err
	}
	return fmt.Errorf("unknown action %q", action)
}

func (m taskManager) logHint() string { return m.logPath() }

package clients

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// command is a client's command. One that npm installed is a batch file, which
// cmd.exe runs: it takes the outer quotes off the line, and what it would
// change in an argument is refused.
func command(ctx context.Context, path string, args []string) (*exec.Cmd, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".cmd", ".bat":
	default:
		return exec.CommandContext(ctx, path, args...), nil
	}
	line := make([]string, 0, len(args)+1)
	for _, a := range append([]string{path}, args...) {
		if strings.ContainsAny(a, "&|<>^%!\"\r\n") || strings.HasSuffix(a, `\`) {
			return nil, fmt.Errorf("%s is a batch file, which cannot take %q", path, a)
		}
		line = append(line, `"`+a+`"`)
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(system, "cmd.exe"))
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /s /c "` + strings.Join(line, " ") + `"`}
	return cmd, nil
}

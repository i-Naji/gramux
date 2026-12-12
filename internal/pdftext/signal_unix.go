//go:build unix

package pdftext

import (
	"os"
	"syscall"
)

// outOfTime reports whether the child was ended by a signal of the
// processor time limit.
func outOfTime(p *os.ProcessState) bool {
	st, ok := p.Sys().(syscall.WaitStatus)
	return ok && st.Signaled() && (st.Signal() == syscall.SIGKILL || st.Signal() == syscall.SIGXCPU)
}

package pdftext

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime/metrics"
	"strings"
	"time"

	"github.com/ledongthuc/pdf"
)

// maxHeap is the heap at which the child gives up.
const maxHeap = 256 << 20

// The child says what went wrong by how it exits; it writes no words of
// its own. The numbers stay clear of those the Go runtime uses.
const (
	exitNotPDF = 10 + iota
	exitMalformed
	exitUnread
	exitMemory
	exitTime
	exitLimits
)

// exitRuntime is how the Go runtime ends a program it cannot go on with.
const exitRuntime = 2

// reason is what went wrong, by how the child ended. Each limit has its own
// end:
//
//   - 10 seconds of real time: the parent kills the child and knows why
//     without asking here.
//   - 10 seconds of processor time, Linux only (RLIMIT_CPU): the kernel
//     kills it. The collector works beside the reader, so this can come
//     before the 10 seconds of real time. Too long as well.
//   - 256 MB of heap: the child's own watch, exitMemory.
//   - 512 MB of data, Linux only (RLIMIT_DATA): the runtime gets no memory
//     and ends the child with exit code 2. This is what stops one huge
//     allocation, which the watch would see too late.
//
// A system that runs out of memory kills with the same signal as the
// processor time limit, and is taken for it.
func reason(exit *exec.ExitError) error {
	if outOfTime(exit.ProcessState) {
		return errTooLong
	}
	switch exit.ExitCode() {
	case exitNotPDF:
		return errNotPDF
	case exitMalformed:
		return errMalformed
	case exitMemory, exitRuntime:
		return errMemory
	case exitTime:
		return errTooLong
	}
	return errUnread
}

// child reads a PDF from in and writes its page count and text to out. It
// touches nothing else. Its result is the exit code.
func child(in io.Reader, out io.Writer) int {
	if err := limit(); err != nil {
		return exitLimits // not without the limits it is here for
	}
	go watch()
	data, err := io.ReadAll(io.LimitReader(in, MaxInput+1))
	if err != nil || len(data) > MaxInput {
		return exitUnread
	}
	text, pages, code := extract(data)
	if code != 0 {
		return code
	}
	if _, err := io.WriteString(out, fmt.Sprintf("%d\n%s", pages, text)); err != nil {
		return exitUnread
	}
	return 0
}

// watch ends the child once its heap is too large, on every system. It also
// ends one whose parent is no longer there to stop it.
func watch() {
	heap := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	for end := time.Now().Add(2 * timeout); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if metrics.Read(heap); heap[0].Value.Uint64() > maxHeap {
			os.Exit(exitMemory)
		}
	}
	os.Exit(exitTime)
}

func extract(data []byte) (text string, pages, code int) {
	defer func() {
		if recover() != nil {
			text, pages, code = "", 0, exitMalformed
		}
	}()
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", 0, exitNotPDF
	}
	plain, err := r.GetPlainText()
	if err != nil {
		return "", 0, exitUnread
	}
	var b strings.Builder
	// One byte more than is shown says that there is more.
	if _, err := io.Copy(&b, io.LimitReader(plain, MaxText+1)); err != nil {
		return "", 0, exitUnread
	}
	return b.String(), r.NumPage(), 0
}

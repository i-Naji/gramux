//go:build unix

package pdftext

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == Command && len(os.Environ()) > 0 {
		os.Exit(99)
	}
	Hook()
	os.Exit(m.Run())
}

// made is a PDF whose page tree says it has count pages and names its one
// page kids times.
func made(count string, kids int, content string) []byte {
	var b bytes.Buffer
	var off []int
	obj := func(s string) {
		off = append(off, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(off), s)
	}
	b.WriteString("%PDF-1.4\n")
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj("<< /Type /Pages /Count " + count + " /Kids [" + strings.Repeat("3 0 R ", kids) + "] >>")
	obj("<< /Type /Page /Parent 2 0 R /Contents 4 0 R /Resources << >> >>")
	obj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content))
	x := b.Len()
	b.WriteString("xref\n0 5\n0000000000 65535 f \n")
	for _, at := range off {
		fmt.Fprintf(&b, "%010d 00000 n \n", at)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 5 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", x)
	return b.Bytes()
}

// noChild fails the test if a child of this process is left, running or
// not waited for.
func noChild(t *testing.T) {
	t.Helper()
	if pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); err != syscall.ECHILD {
		t.Errorf("a child is left: %d %v", pid, err)
	}
}

func TestThePagesTextIsReturned(t *testing.T) {
	text, pages, err := Extract(t.Context(), bytes.NewReader(made("2", 2, "BT (hello) Tj ET")))
	if err != nil || pages != 2 || strings.Count(text, "hello") != 2 {
		t.Errorf("text %q, %d pages, %v", text, pages, err)
	}
	noChild(t)
}

func TestALongTextIsCutAndSaysSo(t *testing.T) {
	text, pages, err := Extract(t.Context(), bytes.NewReader(made("8", 8, "BT ("+strings.Repeat("a", 100<<10)+") Tj ET")))
	if err != nil || pages != 8 || len(text) > MaxText+32 || !strings.HasSuffix(text, "[cut at 512 KB]") {
		t.Errorf("%d bytes of text, %d pages, %v", len(text), pages, err)
	}
}

// A PDF of 434 bytes that claims two thousand million pages, and one of 120
// KB whose text is 300 MB.
func TestACraftedPDFCostsThisProcessNothing(t *testing.T) {
	for name, c := range map[string]struct {
		data []byte
		want error
	}{
		"a walk without an end": {made("2000000000", 1, "BT (hello) Tj ET"), errTooLong},
		"a text without an end": {made("3000", 3000, "BT ("+strings.Repeat("a", 100<<10)+") Tj ET"), errMemory},
	} {
		t.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			began := time.Now()
			text, _, err := Extract(t.Context(), bytes.NewReader(c.data))
			took := time.Since(began)
			runtime.ReadMemStats(&after)
			// Reading until the memory is gone may take all the time there
			// is, in real time or, on Linux, in processor time.
			if text != "" || !errors.Is(err, c.want) && !errors.Is(err, errTooLong) {
				t.Errorf("%d bytes of text, error %v, want %v", len(text), err, c.want)
			}
			if took > 12*time.Second {
				t.Errorf("it took %s", took)
			}
			// Everything allocated, also what was freed again.
			if grown := after.TotalAlloc - before.TotalAlloc; grown > 32<<20 {
				t.Errorf("this process allocated %d MB", grown>>20)
			}
			noChild(t)
		})
	}
}

func TestWhatIsNoPDFIsAnErrorInPlainWords(t *testing.T) {
	for name, data := range map[string]string{"nothing": "", "words": "%PDF-1.4 not really", "a cut file": string(made("1", 1, "BT (hello) Tj ET")[:200])} {
		if text, _, err := Extract(t.Context(), strings.NewReader(data)); text != "" || !errors.Is(err, errNotPDF) {
			t.Errorf("%s: %q %v", name, text, err)
		}
	}
}

// zeros is endless input that counts what was taken of it.
type zeros struct{ taken int }

func (z *zeros) Read(p []byte) (int, error) { clear(p); z.taken += len(p); return len(p), nil }

func TestInputOverTheCapStopsTheReading(t *testing.T) {
	z, began := &zeros{}, time.Now()
	if _, _, err := Extract(t.Context(), z); !errors.Is(err, errTooLarge) {
		t.Errorf("error: %v", err)
	}
	if z.taken > MaxInput+1<<20 || time.Since(began) > 5*time.Second {
		t.Errorf("%d bytes were taken in %s", z.taken, time.Since(began))
	}
	noChild(t)
}

func TestOnePDFIsReadAtATime(t *testing.T) {
	began, first := make(chan struct{}), make(chan error, 1)
	slow, cancel := context.WithCancel(t.Context())
	go func() {
		r, w := io.Pipe()
		go func() { _, _ = w.Write([]byte("%PDF-1.4\n")); close(began) }()
		defer r.Close()
		_, _, err := Extract(slow, struct{ io.Reader }{r})
		first <- err
	}()
	<-began
	short, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	if _, _, err := Extract(short, bytes.NewReader(made("1", 1, "BT (hello) Tj ET"))); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a second PDF beside the first: %v", err)
	}
	cancel() // its caller went away
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Errorf("the first: %v", err)
	}
	if _, _, err := Extract(t.Context(), bytes.NewReader(made("1", 1, "BT (hello) Tj ET"))); err != nil {
		t.Errorf("the next: %v", err)
	}
	noChild(t)
}

// The child of every test here ends with an odd code if it is handed any
// environment, see TestMain.
func TestTheChildStartsWithAnEmptyEnvironment(t *testing.T) {
	t.Setenv("GRAMUX_TEST_SECRET", "x")
	if _, _, err := Extract(t.Context(), bytes.NewReader(made("1", 1, "BT (hello) Tj ET"))); err != nil {
		t.Error(err)
	}
}

func TestAProgramThatIsNotItsOwnChildStartsNone(t *testing.T) {
	hooked.Store(false)
	defer hooked.Store(true)
	if _, _, err := Extract(t.Context(), strings.NewReader("x")); !errors.Is(err, errNoChild) {
		t.Errorf("error: %v", err)
	}
}

// What the limits do to a child, seen from outside.
func TestHowTheChildEndedIsToldApart(t *testing.T) {
	for script, want := range map[string]error{
		"kill -KILL $$": errTooLong, // the processor time limit
		"kill -XCPU $$": errTooLong,
		"kill -SEGV $$": errUnread,
		"exit 2":        errMemory, // the Go runtime, when it gets no memory
		"exit 13":       errMemory,
		"exit 11":       errMalformed,
		"exit 1":        errUnread,
	} {
		var exit *exec.ExitError
		if err := exec.Command("/bin/sh", "-c", script).Run(); !errors.As(err, &exit) {
			t.Fatalf("%s: %v", script, err)
		}
		if got := reason(exit); got != want {
			t.Errorf("%s: %v, want %v", script, got, want)
		}
	}
}

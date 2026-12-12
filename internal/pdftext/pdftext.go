// Package pdftext takes the text out of a PDF in a child process. A PDF is
// someone else's file: a crafted one can lead the reader into a walk
// without an end, or make it take all the memory there is, and neither can
// be stopped inside the process it happens in. The child is this same
// program, started as the hidden command "__pdf-text" with the PDF on its
// standard input and nothing else: no environment, no arguments, no file.
package pdftext

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Command is the hidden command a program is started with as the child.
const Command = "__pdf-text"

const (
	// MaxInput is the largest PDF that is read.
	MaxInput = 20 << 20
	// MaxText is the most text that is returned; the rest is cut off, and
	// the text says so.
	MaxText = 512 << 10
	// timeout is how long the child may take.
	timeout = 10 * time.Second
)

// What went wrong, in words for the person who asked for the text. Nothing
// of the child's own output is in them.
var (
	errTooLarge  = errors.New("it is larger than 20 MB")
	errTooLong   = errors.New("reading it took too long")
	errMemory    = errors.New("reading it took too much memory")
	errNotPDF    = errors.New("not a PDF this reader understands")
	errMalformed = errors.New("the PDF is malformed")
	errUnread    = errors.New("its text could not be read")
	errNoChild   = errors.New("this program cannot start a reader")
)

// hooked is set once Hook ran.
var hooked atomic.Bool

// Hook lets a program be its own child. main calls it before anything else:
// in the child it reads the PDF and does not return. Extract refuses to
// work in a program that did not call it, since the "child" would then be
// that program doing its usual work once more.
func Hook() {
	if len(os.Args) == 2 && os.Args[1] == Command {
		os.Exit(child(os.Stdin, os.Stdout))
	}
	hooked.Store(true)
}

// turn holds the one child that may run at a time.
var turn = make(chan struct{}, 1)

// Extract returns the text of the PDF in r and how many pages the PDF says
// it has. It waits while another PDF is read. The child is gone when it
// returns.
func Extract(ctx context.Context, r io.Reader) (text string, pages int, err error) {
	if !hooked.Load() {
		return "", 0, errNoChild
	}
	exe, err := os.Executable()
	if err != nil {
		return "", 0, errNoChild
	}
	select {
	case turn <- struct{}{}:
		defer func() { <-turn }()
	case <-ctx.Done():
		return "", 0, ctx.Err()
	}
	run, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	in := &input{r: r, left: MaxInput, stop: cancel}
	var out output
	cmd := exec.CommandContext(run, exe, Command)
	cmd.Env = []string{} // nil would hand over the service's, with its secrets
	cmd.Stdout, cmd.WaitDelay = &out, time.Second
	// The copying is done here, not by cmd: its Wait would also wait for a
	// reader that gives nothing, however long ago the child was stopped.
	to, err := cmd.StdinPipe()
	if err != nil {
		return "", 0, errNoChild
	}
	if err := cmd.Start(); err != nil {
		_ = to.Close()
		return "", 0, errNoChild
	}
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(to, in) // a child that got too little says so itself
		_ = to.Close()
	}()
	err = cmd.Wait()
	select {
	case <-copied: // r is the caller's again
	case <-time.After(time.Second):
	}
	var exit *exec.ExitError
	switch {
	case in.over.Load():
		return "", 0, errTooLarge
	case err == nil:
		return out.read()
	case ctx.Err() != nil:
		return "", 0, ctx.Err()
	case run.Err() != nil:
		return "", 0, errTooLong
	case errors.As(err, &exit):
		return "", 0, reason(exit)
	}
	return "", 0, errUnread
}

// input passes on at most left bytes, and stops the child at one more.
type input struct {
	r    io.Reader
	left int64
	over atomic.Bool
	stop func()
}

func (i *input) Read(p []byte) (int, error) {
	n, err := i.r.Read(p)
	if i.left -= int64(n); i.left < 0 {
		i.over.Store(true)
		i.stop()
		return 0, errTooLarge
	}
	return n, err
}

// output is what the child wrote: the number of pages on a line, then the
// text. It takes no more than a child that works as it should writes.
type output struct{ b bytes.Buffer }

func (o *output) Write(p []byte) (int, error) {
	if o.b.Len()+len(p) > MaxText+64 {
		return 0, errUnread
	}
	return o.b.Write(p)
}

func (o *output) read() (text string, pages int, err error) {
	head, text, found := strings.Cut(o.b.String(), "\n")
	pages, err = strconv.Atoi(head)
	if !found || err != nil {
		return "", 0, errUnread
	}
	if len(text) > MaxText {
		return strings.ToValidUTF8(text[:MaxText], "") + "\n[cut at 512 KB]", pages, nil
	}
	return strings.ToValidUTF8(text, ""), pages, nil
}

package pdftext

import "syscall"

// limit has the kernel stop a child that takes too much: 10 seconds of
// processor time, and 512 MB of memory for data.
//
// The memory limit is RLIMIT_DATA, not RLIMIT_AS. A 64-bit Go program
// reserves more than 512 MB of addresses before main runs, for the page
// tables of its heap, without using them. RLIMIT_AS counts those, so at 512
// MB the heap could never grow again and no PDF would be read. RLIMIT_DATA
// counts what can be written to, which is what a crafted PDF makes grow.
func limit() error {
	for _, l := range []struct {
		what int
		most uint64
	}{{syscall.RLIMIT_CPU, 10}, {syscall.RLIMIT_DATA, 512 << 20}} {
		var now syscall.Rlimit
		if err := syscall.Getrlimit(l.what, &now); err != nil {
			return err
		}
		// Only ever down: a limit already lower stays.
		most := min(l.most, now.Max)
		// Both are set: the runtime ignores the warning signal at the soft
		// limit, and the kernel kills at the hard one.
		if err := syscall.Setrlimit(l.what, &syscall.Rlimit{Cur: most, Max: most}); err != nil {
			return err
		}
	}
	return nil
}

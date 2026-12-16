package main

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// noReader reports whether nobody reads from the pipe any more.
func noReader(f *os.File) bool {
	const (
		pipeLocalInformation = 24
		connected            = 3
	)
	// FILE_PIPE_LOCAL_INFORMATION: ten numbers, the ninth is the state.
	var info [10]uint32
	var status windows.IO_STATUS_BLOCK
	err := windows.NtQueryInformationFile(windows.Handle(f.Fd()), &status, (*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), pipeLocalInformation)
	return err == nil && info[8] != connected
}

// watchParent tells whether the process that started this one has ended. Its
// number does not change then, so this holds on to the process itself.
func watchParent() (gone func() bool, done func()) {
	parent, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(os.Getppid()))
	if err != nil {
		return func() bool { return false }, func() {}
	}
	return func() bool {
		event, err := windows.WaitForSingleObject(parent, 0)
		return err == nil && event == windows.WAIT_OBJECT_0
	}, func() { _ = windows.CloseHandle(parent) }
}

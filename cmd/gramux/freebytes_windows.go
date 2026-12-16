package main

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

func freeBytes(file string) (int64, bool) {
	dir, err := windows.UTF16PtrFromString(filepath.Dir(file))
	if err != nil {
		return 0, false
	}
	var free uint64
	err = windows.GetDiskFreeSpaceEx(dir, &free, nil, nil)
	return int64(free), err == nil
}

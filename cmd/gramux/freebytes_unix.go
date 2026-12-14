//go:build darwin || linux

package main

import "golang.org/x/sys/unix"

func freeBytes(file string) (int64, bool) {
	var st unix.Statfs_t
	err := unix.Statfs(file, &st)
	return int64(st.Bavail) * int64(st.Bsize), err == nil
}

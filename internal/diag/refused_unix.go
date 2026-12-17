//go:build !windows

package diag

import "syscall"

const refused = syscall.ECONNREFUSED

//go:build !darwin && !linux && !windows

package sqlite

import "errors"

// renameNew is not available here.
func renameNew(_, _ string) error { return errors.ErrUnsupported }

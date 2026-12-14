package app

import (
	"errors"
)

var (
	// ErrNotFound means there is no such job for this caller. A job of
	// another tenant or account is reported the same way.
	ErrNotFound = errors.New("app: not found")
	// ErrNotReady means the job has no result yet.
	ErrNotReady = errors.New("app: no result yet")
)

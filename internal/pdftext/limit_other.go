//go:build !linux

package pdftext

// limit does nothing here: other systems have no memory limit that works.
// The child's own watch and the parent's timeout remain.
func limit() error { return nil }

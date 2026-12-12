//go:build !unix

package pdftext

import "os"

// outOfTime is false: without signals there is no processor time limit.
func outOfTime(*os.ProcessState) bool { return false }

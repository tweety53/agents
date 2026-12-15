package client

import "testing"

// LowerResponseCap sets the response-body cap for one test, so a boundary
// test sends kilobytes, not mebibytes. The caller must not run in
// parallel: the cap is a package var.
func LowerResponseCap(t *testing.T, n int64) {
	t.Helper()
	old := maxResponseBytes
	maxResponseBytes = n
	t.Cleanup(func() { maxResponseBytes = old })
}

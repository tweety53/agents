package api

import (
	"testing"
)

// LowerBodyCaps sets the generic request-body cap and the change-file cap
// for one test, so a boundary test sends bytes, not mebibytes. The caller
// must not run in parallel: the caps are package vars.
func LowerBodyCaps(t *testing.T, request, changeFile int64) {
	t.Helper()
	oldReq, oldFile := maxRequestBodyBytes, maxChangeFileBytes
	maxRequestBodyBytes, maxChangeFileBytes = request, changeFile
	t.Cleanup(func() { maxRequestBodyBytes, maxChangeFileBytes = oldReq, oldFile })
}

// BodyCaps reports the current generic request-body cap and change-file cap.
func BodyCaps() (request, changeFile int64) { return maxRequestBodyBytes, maxChangeFileBytes }

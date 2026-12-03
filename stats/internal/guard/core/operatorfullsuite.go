package core

// OperatorFullSuiteVar is the variable only the operator sets to start a whole test suite:
// run-verify-list -full and the block-unsafe-commands hook refuse a full suite without it.
const OperatorFullSuiteVar = "FLOW_OPERATOR_FULL_SUITE"

// OperatorFullSuite is whether getenv sets OperatorFullSuiteVar to "1"; a nil getenv sets nothing.
func OperatorFullSuite(getenv func(string) string) bool {
	return getenv != nil && getenv(OperatorFullSuiteVar) == "1"
}

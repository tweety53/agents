package harvest

// AttributeAgentFileRecordsForTest exposes attributeAgentFileRecords to
// harvest_test's black-box tests.
var AttributeAgentFileRecordsForTest = attributeAgentFileRecords

// EncodePatchesForTest exposes encodePatches to harvest_test's black-box
// tests -- every other test of it goes through Watcher.RunOnce, the one
// real entry point, but the signals wire shape is more directly pinned by
// calling it straight over a hand-built Delta.
var EncodePatchesForTest = encodePatches

// SplitInt64ForTest exposes splitInt64 to harvest_test's black-box tests
// -- the largest-remainder rule is a pure function whose contract (exact
// conservation, spread remainder) is more directly pinned by calling it
// straight than by driving full attribution records at it.
var SplitInt64ForTest = splitInt64

// MatchSessionTokensForTest exposes matchSessionTokens to harvest_test's
// black-box tests -- its many-tokens contract is pinned more directly by
// calling it straight than by driving a binder per token through RunOnce.
var MatchSessionTokensForTest = (*Watcher).matchSessionTokens

// JudgeInvocationsForTest and RunVerifyListBeginFromInvocationForTest
// expose the command parser to harvest_test's black-box tests -- its loop
// terminators are pinned more directly over a command string than through
// a transcript driven at RunOnce.
var (
	JudgeInvocationsForTest                 = judgeInvocations
	RunVerifyListBeginFromInvocationForTest = runVerifyListBeginFromInvocation
)
var BestDispatchWindow = bestDispatchWindow

// The unattributed reason constants, exposed so harvest_test pins
// internal/records' copy of them against the constants themselves.
const (
	ReasonSessionNeverBoundForTest   = reasonSessionNeverBound
	ReasonSessionAmbiguousForTest    = reasonSessionAmbiguous
	ReasonSettleDroppedForTest       = reasonSettleDropped
	ReasonStampPairingDroppedForTest = reasonStampPairingDropped
	ReasonDispatchMetaGaveUpForTest  = reasonDispatchMetaGaveUp
)

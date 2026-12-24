package harvest

import "time"

// AttributeAgentFileRecordsForTest exposes attributeAgentFileRecords to
// harvest_test's black-box tests.
var AttributeAgentFileRecordsForTest = attributeAgentFileRecords

// EncodePatchesForTest exposes encodePatches to harvest_test's black-box
// tests -- every other test of it goes through Watcher.RunOnce, the one
// real entry point, but the signals wire shape is more directly pinned by
// calling it straight over a hand-built Delta.
var EncodePatchesForTest = encodePatches

// ReasonDispatchMetaGaveUpForTest lets harvest_test pin internal/records'
// copy of the reason against the constant itself.
const ReasonDispatchMetaGaveUpForTest = reasonDispatchMetaGaveUp

// SetNowForTest replaces the clock w measures agLaunchWait on.
func (w *Watcher) SetNowForTest(now func() time.Time) { w.now = now }

// AgLaunchWaitForTest is how long a keyless Antigravity subagent waits.
const AgLaunchWaitForTest = agLaunchWait

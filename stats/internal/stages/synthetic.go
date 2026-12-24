package stages

// SyntheticChangeUpdatedBy marks a change row a stage mark's begin handler
// bootstrapped (internal/api/stages.go) only so the mark has somewhere to attach;
// no real `state set` writes it. The CLI (cmd/flow/state.go) reads it back to
// report `"synthetic": true` from `state get`.
const SyntheticChangeUpdatedBy = "flow stage begin (synthetic)"

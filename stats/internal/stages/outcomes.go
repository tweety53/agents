package stages

// OutcomeCompleted is the outcome `flow stage end` writes for successful work.
// Every reader keying stage_runs.outcome on success must use this constant: a
// drifted spelling would, for one, read as no panel ever having run.
const OutcomeCompleted = "completed"

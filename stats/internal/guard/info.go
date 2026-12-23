package guard

// Meta is what a guard does, and whether the operator approved it as useful.
type Meta struct {
	Does     string `json:"does"`
	Approved bool   `json:"approved"`
}

// Group is one panel of the dashboard's Flow guards page.
type Group struct {
	Title  string   `json:"title"`
	Note   string   `json:"note"`
	Guards []string `json:"guards"`
}

// Info is edited by hand: a guard missing here shows neither.
var Info = map[string]Meta{
	"check-visual-trigger": {Does: "Tells the verify stage whether a diff touches ui paths, so the UI check runs", Approved: true},
	"check-graph-trigger":  {Does: "Tells the verify stage whether a diff touches graph check paths, so the graph-checker runs", Approved: true},
	"check-tmp-log":        {Does: "Refuses a worktree whose tracked files still hold a graph check temporary log line", Approved: true},
	"visual-verdict":       {Does: "Checks that visual verifiers passed the committed UI state and left no FAIL standing", Approved: true},
	"kickoff-worktree":     {Does: "Creates a change's worktree on its own branch and records its base", Approved: true},
	"prepare-workspace":    {Does: "Validates ## workspace isolation, exports per-worktree env vars; with --create also renders the change's design frames", Approved: true},
	"workspace-remove":     {Does: "Stops worktree processes, runs workspace remove, and deletes the worktree and branch", Approved: true},
	"resolve-base-branch":  {Does: "The single place the base branch of a worktree is resolved; prints the bare branch name", Approved: true},
	"project-get":          {Does: "Reads one section of a project's .flow/project.md", Approved: true},
	"review-diff":          {Does: "Writes a combined panel review diff across worktree:base pairs, applying ## panel diff exclude globs", Approved: true},
	"integrate-change":     {Does: "The mechanical half of a bare /flow at IN_PROGRESS: integrate, then cleanup, through the guards", Approved: true},
	"older-file":           {Does: "Files a landing project's recorded older defects into Jira Older issues buckets, never blocking the landing", Approved: false},
	"plan-check":           {Does: "Reviews an approved plan and decides its tasks' dependencies and paths, review panel and visual verdict in one headless call", Approved: true},
	"review-decide":        {Does: "Decides whether a /flow-interactive request needs review by primary and on which pair, in one headless call", Approved: true},
	"pair-judge":           {Does: "Picks the model and effort of one judged dispatch from its role's allowed pairs", Approved: true},
	"run-verify-list":      {Does: "Runs a project's lint, test or visual list for a worktree and stamps the green commit", Approved: true},
}

// Groups are the panels the page draws, in order: every script of flow-guard by
// what it is for. A guard missing here lands in Other.
var Groups = []Group{
	{Title: "Checks", Note: "gates that can refuse", Guards: []string{"check-visual-trigger", "check-graph-trigger", "check-tmp-log"}},
	{Title: "Verify and test tooling", Note: "run, scope and prove the project's tests and captures", Guards: []string{"run-verify-list", "visual-verdict"}},
	{Title: "Workspace and git", Note: "worktrees, bases and the main checkout", Guards: []string{"kickoff-worktree", "prepare-workspace", "workspace-remove", "resolve-base-branch", "project-get", "review-diff"}},
	{Title: "Pipeline orchestration", Note: "plan, land and tidy a change", Guards: []string{"integrate-change", "older-file", "plan-check", "review-decide", "pair-judge"}},
}

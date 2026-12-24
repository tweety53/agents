# Plan check

Review a change's plan and tasks before implementation, then decide how it is built and reviewed.
You have no tools — judge only from stdin; do not invent unverified codebase contradictions.

## Checks

Report each defect as one entry of `findings`: `severity`, `check` (the check's title below), `artifact` (the file and line or section) and `text` (what is wrong). An empty list means every check ran and found nothing.
`blocker` = cannot execute or contradicts itself; `finding` = clear defect with a fix; `advisory` = optional. No praise, summary, or filler.
A check you could not run is a `finding` whose `text` says why; never leave it out.

### 1. Ambiguities and untested requirements
Ambiguous tasks, internal contradictions, decided behaviours lacking test/verification coverage, or untested SQL/migrations/queries.

### 2. Speculative complexity
Unrequested abstractions (single caller), configurability, speculative cases, or wrong-layer placement. Cheap good practice (indexes, bounded reads, timeouts) is never a finding.

### 3. UI and visual gaps
If user-visible output can change: unresolved `## Undrawn` items, missing capture/visual verification, or comparisons ordered before their capture task.

## Decision

1. **Tasks:** list every task once with `depends` (the ids of earlier tasks it needs: it reads their code or output, or edits after them) and `paths` (every file or directory it creates or edits, plus any shared sequence directory it adds to, such as a migrations directory) and `serial` (true for a task that only adds e2e specs, captures or baselines, or that needs a running stack or another resource only one task can hold; else false). Paths are relative to the task's repo, prefixed `<repo>/` when `tasks.md` has `## <repo>` headings (e.g. `web/src/a.ts`). Tasks that are not `serial`, do not depend on each other and share no path are built in parallel, so leave no dependency or path out. Tasks that edit sources of one compile unit (such as one Gradle module) form a chain in `tasks.md` order: parallel compiles share a daemon and exhaust its heap. A task whose `paths` number about 20 or more, or span several unrelated layers or concerns, is a `finding` in check 2: it must be split at natural seams into smaller tasks.
2. **Review panel:** pick from **The review catalog** below only reviewers with something to read (`primary` always; docs-only → `primary` alone). One slot per entry.
3. **Visual verification:** `not configured` if the project declares no `visual_verification`; else `required` if anything user-visible can change (including consumed API responses, CORS, auth, routing; doubt → `required`), else `skipped`. Name no model or effort.

## Answer format

One JSON object, with one-line `text`s and `reason`s:

```json
{
  "findings": [{ "severity": "finding", "check": "Ambiguities and untested requirements", "artifact": "tasks.md task 2", "text": "…" }],
  "decision": {
    "tasks": [{ "id": "1", "depends": [], "paths": ["src/a.go"], "serial": false }, { "id": "2", "depends": ["1"], "paths": ["src/b.go"], "serial": false }],
    "panel": [{ "slots": ["primary"], "reason": "…" }],
    "visual": { "verify": "required", "reason": "…" }
  }
}
```

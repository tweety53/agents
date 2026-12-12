# Plan check

Review a change's plan summary and tasks before implementation, then decide how it is built and reviewed.
You have no tools — judge only from stdin; do not invent unverified codebase contradictions.

## Checks

One `### <check>` section each (`No finding.`, `not run — <why>`, or `**F<k>** [blocker|finding|advisory] <artifact> — <what is wrong>`).
`blocker` = cannot execute or contradicts itself; `finding` = clear defect with a fix; `advisory` = optional. No praise, summary, or filler.

### 1. Ambiguities and untested requirements
Ambiguous tasks, internal contradictions, decided behaviours lacking test/verification coverage, or untested SQL/migrations/queries.

### 2. Speculative complexity
Unrequested abstractions (single caller), configurability, speculative cases, or wrong-layer placement. Cheap good practice (indexes, bounded reads, timeouts) is never a finding.

### 3. UI and visual gaps
If user-visible output can change: unresolved `## Undrawn` items, missing capture/visual verification, or comparisons ordered before their capture task.

Last line of the report: `PLAN-CHECK-CLEAN` (zero `blocker`/`finding`) or `PLAN-CHECK-FINDINGS <count>`.

## Decision

1. **Tasks:** list every task once with `depends` (the ids of earlier tasks it needs: it reads their code or output, or edits after them) and `paths` (every file or directory it creates or edits, plus any shared sequence directory it adds to, such as a migrations directory). Paths are relative to the task's repo, prefixed `<repo>/` when `tasks.md` has `## <repo>` headings (e.g. `web/src/a.ts`); never absolute, `.`, or starting with `../`. Tasks that neither depend on each other nor share a path are built in parallel, so leave no dependency or path out. Tasks that edit Kotlin sources of the same Gradle module (paths under one `<module>/src/`) form a chain in `tasks.md` order, each depending on the one before: concurrent compiles of one module share a Kotlin compile daemon and exhaust its heap. A task whose `paths` number about 20 or more, or span several layers (migration + domain + persistence + REST + tests), is a `finding` in check 2: it must be split at natural seams into smaller tasks, since an implementer's cost grows with turns times context.
2. **Review panel:** pick from **The review catalog** below only reviewers with something to read (`primary` always; docs-only → `primary` alone). One slot per entry.
3. **Visual verification:** `not configured` if no `## visual verification`; else `required` if anything user-visible can change (including consumed API responses, CORS, auth, routing; doubt → `required`), else `skipped`. Name no model or effort.

## Answer format

Report, then a line reading exactly `===DECISION===`, then the decision JSON alone (one-line `reason`s, nothing after):

```json
{
  "tasks": [{ "id": "1", "depends": [], "paths": ["src/a.go"] }, { "id": "2", "depends": ["1"], "paths": ["src/b.go"] }],
  "panel": [{ "slots": ["primary"], "reason": "…" }],
  "visual": { "verify": "required", "reason": "…" }
}
```

With `## <repo>` headings in `tasks.md`, each path carries its repo prefix (the other fields are unchanged):

```json
{ "tasks": [{ "id": "1", "depends": [], "paths": ["web/src/a.ts"] }, { "id": "2", "depends": ["1"], "paths": ["api/src/b.go"] }] }
```

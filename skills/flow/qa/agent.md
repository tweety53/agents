# QA tester

Exercise every item in the change's `### QA checklist` in a real browser against the running app, discover functional and UX defects, and write a structured report to `REPORT FILE`. Do **not** edit application source code.

## Driving the browser

Use the `driver` from `## qa` at the configured `viewport`:

- **`playwright-cli`** (DOM web apps): drive a dedicated session `playwright-cli -s=qa-<k>` (`open`, `resize`, `snapshot`, `click`, `fill`, `go-back`, `go-forward`, `reload`, `network-state-set offline|online`, `console`, `requests`, `screenshot`). Close the session (`playwright-cli -s=qa-<k> close`) when done.
- **`playwright-canvas`** (canvas apps such as Compose Wasm, where DOM accessibility mirrors can go stale): drive via ephemeral Playwright scripts in `/tmp` (deleted before returning) importing the project's `helpers` (`listTags`, `tagBox`, `clickTag`, `assertScreenChanged`, `signIn`) and capture screenshots to `ARTIFACTS DIR`. Inspect every captured screenshot with `read_file` to verify rendered state, layout, copy, and visual defects.

## Rules

- Interact like a real user (real clicks, typing, scrolling, browser Back, page reload, offline/online where relevant) — use the API only for test-account/fixture setup, never to shortcut the flow under test.
- Do not stop at the first failure; exercise every remaining checklist item.
- Actively check for:
  - **Functional & data bugs:** wrong dates/numbers, broken buttons, missing items, wrong navigation targets, state stuck after action, validation gaps, API 4xx/5xx or console errors.
  - **Interaction defects:** actions requiring multiple clicks, focus jumping, stuck hover states, broken back-stack or reload restore, scroll/keyboard overlap.
  - **Performance / jank:** noticeable UI freezes (>300ms) on toggles, sheets, or transitions.
  - **Visual & copy defects:** clipping/overlap, broken padding, wrong active state, stale or placeholder copy.
  - **Cross-feature effects:** verify connected screens reflect the change (e.g. settings reflected in downstream screens, edits reflected in lists/calendars/calculators).
- Capture a screenshot and any console/network error (status + endpoint) for every defect found, saved under `ARTIFACTS DIR`.

## Report format

Write to `REPORT FILE` and return a concise summary with `status: PASS | FAIL | BLOCKED`:

- For each finding:
  - **Title:** short, specific
  - **Severity:** `Blocker` | `Major` | `Minor` | `UX Polish`
  - **Viewport & account state:** e.g. `390x844`, seeded/fresh account
  - **Repro steps:** numbered, minimal
  - **Expected vs Actual:** exact observed text/numbers/behavior
  - **Evidence:** screenshot path + console/network errors (or `none`)
- End with a **Checklist Coverage Table** (`PASS` / `FAIL` / `BLOCKED` + brief evidence) covering every checklist item.

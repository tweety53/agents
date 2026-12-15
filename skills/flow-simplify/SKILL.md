---
name: flow-simplify
description: Read-only audit of a repository for simplifications — fewer moving parts, faster app performance, builds, and test suites, less code and bloat. Supports conservative (default, behavior-preserving) and radical (behavior changes allowed) modes. Use only when explicitly invoked via /flow-simplify.
argument-hint: "[conservative|radical] [target]"
disable-model-invocation: true
license: MIT
---

Read-only audit. Edit nothing.

Arguments: `/flow-simplify [conservative|radical] [target]`
- `conservative` (default): keep behavior identical; propose only behavior-preserving simplifications.
- `radical`: behavior changes are allowed — also identify features, options, compatibility shims, fallback paths, abstractions, contracts, or workflows whose complexity outweighs their value and can be cut, merged, or redesigned for disproportionate simplicity, speed, or deletion.
- If the first word is `conservative` or `radical`, strip it as the mode and use any remaining text as the free-form target; otherwise default to `conservative` and treat all arguments as the free-form target. When no target is given, audit the current repository.

Measure before judging: inspect the target's structure, code, dependencies, build, test suites, app performance, and runtime/disk footprint (never search from `/` or `~`). Identify anything unnecessary, redundant, slow, or overcomplicated that can be removed, collapsed, or sped up within the chosen mode.

Output:
- Group concrete findings by category, ranked by impact within each category, numbered sequentially across the whole report (`1.`, `2.`, `3.`, ...) with no artificial cap.
- Prefix each category heading and each subitem label (`Measured`, `Cost`, `Fix`, `Behavior change`, `Risks / Mitigation`, `Files`) with an appropriate emoji.
- In `radical` mode, include `Behavior change` on every finding that changes behavior (stating concretely what changes, breaks, or is dropped; omit on behavior-preserving findings) and `Risks / Mitigation` on every finding. Omit both in `conservative` mode.
- Put each subitem on its own line, with nested bullets for individual measurements, costs, fix steps, behavior changes, risks/mitigations, and exact absolute file paths:

```markdown
### <emoji> <Category>

- **1. <Short finding title>**
  - <emoji> **Measured**
    - <metric / count / size>
  - <emoji> **Cost**
    - <concrete impact>
  - <emoji> **Fix**
    - <simplest replacement>
  - <emoji> **Behavior change** *(radical mode only, when behavior changes)*
    - <what changes, breaks, or is dropped>
  - <emoji> **Risks / Mitigation** *(radical mode only)*
    - <concrete risk and how to mitigate it>
  - <emoji> **Files**
    - <exact absolute path(s)>
```

- No preamble, no recap, no unmeasured or speculative rewrites.

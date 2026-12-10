---
name: flow-simplify
description: Read-only audit of a repository for behavior-preserving simplifications — fewer moving parts, faster app performance, builds, and test suites, less code and bloat. Use only when explicitly invoked via /flow-simplify.
disable-model-invocation: true
license: MIT
---

Read-only audit. Edit nothing; keep behavior identical.

Measure before judging: inspect the repository's structure, code, dependencies, build, test suites, app performance, and runtime/disk footprint (never search from `/` or `~`). Identify anything unnecessary, redundant, slow, or overcomplicated that can be removed, collapsed, or sped up.

Output:
- Group concrete findings by category, ranked by impact within each category, numbered sequentially across the whole report (`1.`, `2.`, `3.`, ...) with no artificial cap.
- Prefix each category heading and each subitem label (`Measured`, `Cost`, `Fix`, `Files`) with an appropriate emoji.
- Put each subitem on its own line, with nested bullets for individual measurements, costs, fix steps, and exact absolute file paths:

```markdown
### <emoji> <Category>

- **1. <Short finding title>**
  - <emoji> **Measured**
    - <metric / count / size>
  - <emoji> **Cost**
    - <concrete impact>
  - <emoji> **Fix**
    - <simplest replacement>
  - <emoji> **Files**
    - <exact absolute path(s)>
```

- No preamble, no recap, no speculative rewrites.

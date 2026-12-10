---
name: flow-simplify
description: Read-only audit of a repository for behavior-preserving simplifications — fewer moving parts, faster app performance, builds, and test suites, less code and bloat. Use only when explicitly invoked via /flow-simplify.
disable-model-invocation: true
license: MIT
---

Read-only audit. Edit nothing; keep behavior identical.

Measure before judging: inspect the repository's structure, code, dependencies, build, test suites, app performance, and runtime/disk footprint (never search from `/` or `~`). Identify anything unnecessary, redundant, slow, or overcomplicated that can be removed, collapsed, or sped up.

Output:
- Ranked bullet list of concrete findings by impact (no artificial cap).
- Per finding: exact absolute paths + measured numbers → current cost → simplest replacement.
- No preamble, no recap, no speculative rewrites.

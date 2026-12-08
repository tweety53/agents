---
name: flow-simplify
description: Read-only audit of a repository for behavior-preserving simplifications — fewer moving parts, faster builds/runtime, less code and disk bloat. Use only when explicitly invoked via /flow-simplify.
disable-model-invocation: true
license: MIT
---

Read-only audit. Edit nothing; report findings ranked by impact.

Measure before judging: run quick size, file-count, module, dependency, and process checks on the repo (never search from `/` or `~`).

Check five lenses — keep behavior identical:
1. **Processes & services** — extra JVMs/containers/hops that can collapse into an existing one.
2. **Architecture & code** — 1:1 interfaces/impls, pass-through adapters/converters, tiny modules adding build overhead.
3. **Build, test & dev tooling** — slow test caching/inputs, bespoke lifecycle scripts, redundant CI/shell wrappers.
4. **Dependencies & config** — dual/compat stacks, unused starters, duplicated settings.
5. **Repo & runtime footprint** — large tracked binaries, git/worktree bloat, oversized sidecars.

Output:
- Ranked bullet list of concrete findings (no artificial cap).
- Per finding: exact absolute paths + measured numbers → current cost → simplest replacement.
- No preamble, no recap, no speculative rewrites.

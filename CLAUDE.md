# Agent Instructions (Claude Code)

This file is the active instruction set for Claude Code sessions in this project.
It contains mandatory rules and an index of project-specific skills.

---

## Mandatory Rules

### Lint Fix Priority

The fix-first lint policy is a **global rule**, installed into the managed block in
`~/.claude/CLAUDE.md` from `<agents repo>/rules/global.mdc`.

What is project-specific is which commands it means. Full list in `<project>/.flow/project.md`'s `## lint`
section — named here so this file states them rather than leaving a placeholder:

```bash
cd stats && gofmt -w .                                  # auto-fix, Go source only — nothing else in
                                                          # this repository has an auto-fix command
printf 'stats/web/src/App.tsx\n' | scripts/flow-guard check-visual-trigger .  # the one guard
                                                          # <project>/.flow/project.md's `## lint` names
cd stats && make -s web-dist && go vet ./... && gofmt -l .  # must exit clean before claiming Go work done
cd stats && make -s web-dist && cd web && npx tsc -b      # must exit clean before claiming SPA work done
```

---

### No incident history in instruction files

Rules, skills, contracts, templates and rationale appendices state the rule and its reason, never the incident behind it.

---

### Written files owe completeness and non-repetition

**A written file owes completeness and non-repetition — both at once, never one in place of the
other.** Non-repetition binds two subjects and no others: the Markdown of the `agents` repository
these rules and skills are authored in, and the artifacts a `/flow*` run generates in any project
— `proposal.md`, `design.md`, `tasks.md`, panel records, self-review reports. A
consuming project's pre-existing documentation is not subject to it. Such a file states a thing once
and does not restate what another file states canonically.

**Cut, never paraphrase.** Delete a restating passage; do not reword one to say the same thing in
fewer words. A normative sentence re-said differently is a changed requirement that no guard
detects, where a deletion is visible in the diff. Never cut a normative sentence, an exit-code
contract, an ordering constraint, a scenario, a worked example, or a recorded reason a rejected
alternative was rejected.

---

### No scripts in bash

Every new script, and any new logic added to an existing one, is Go in `flow-guard`:
`stats/internal/guard/[<package>/]<name>.go`, registered in `guard.Registry`, tested beside it, called as
`flow-guard <name>`. Every non-zero exit of a guard first records `core.Reason(env, <id>)`,
`<id>` a kebab-case name of the verdict, never of its subject (`untasked`, not `fresh`); the Flow
guards page shows these ids. `setup.sh` and `scripts/flow-guard` are the only bash files in
this repository and stay that way; no guard checks it. The full rule is `rules/global.mdc`.

---

### Naming a guard in skill prose

**Prose describing this repository's own guard is not an invocation.** A guard invoked by name
is written `flow-guard <name>`. Prose that describes **this repository's own** lint and test
guards — resolved through `<agents repo>/.flow/project.md`'s `## lint` and `## test` lists
rather than through `flow-guard` on `PATH` — names the guard as
`<agents repo>/scripts/flow-guard <name>` instead of a bare repository-relative path: a bare path there
resolves, for a reader standing in an installed project, against that project's own tree, so the
sentence would name a file the reader may be able to write.

---

### Never stop the dev workspace's stats service or its storage

`flowd` on `127.0.0.1:4173`, the `flow-postgres` container on host port 5433, and the default
`flow` database inside it are the **dev workspace's** service and storage — the store every
`flow` call in every project writes state, stage marks and records through. No agent action stops
or drops them: not `docker compose down`, not `launchctl unload`, not a `kill` on the daemon's pid,
and not to make a later step succeed. Bringing them back up does not repair a run that already fell
through to the on-disk journal.

**Only those.** A worktree's own derived `flow_<id>` database and bucket are per-change artifacts,
and `<project>/scripts/flow-guard workspace remove <id>` drops them during the cleanup run as it should.

The reasoning and that boundary are the `## stop` section of `<project>/.flow/project.md` — canonical for it, and not
restated here. Stopping the dev stack is an operator action; the commands live in that file's
`## run` section and in `<project>/stats/README.md`.

### Reinstall after a change to this repository is fully done

Once a change to this repository has fully landed — on `/flow`, after run 2's cleanup; on `/flow-interactive`, after each request lands — run, from the main checkout:

```bash
./setup.sh global
make -C stats restart
```

`setup.sh global` reinstalls the rules, skills, hooks and guard symlinks every session reads, and
`make restart` rebuilds the `flow` CLI and restarts `flowd`, so the next run acts on what just
landed instead of the copies installed before it. This restart is the one stop of `flowd` the
rule above allows: it brings the service straight back on the new build.

---

## Project Skills (spectre / /flow workflow)

These skills live in `skills/` next to this file (or in `<project>/.claude/skills/` if installed there).
To invoke a skill, type its slash command (`/flow`, `/flow-interactive`, …); the harness loads its
`SKILL.md` through the Skill tool.

Of the skills below only `flow` requires the `spectre` CLI to be installed. The others need
none — reading a spectre tree, or a contract file, is reading markdown.

### Skill index

| Skill directory | Trigger | Purpose |
|-----------------|---------|---------|
| `skills/flow/` | `/flow` | Single-command pipeline: planning behind a design gate, implementation under SDD + TDD behind the decided review panel, and integrate/cleanup across the same three-state pipeline, pausing only at the human gates. Re-run to resume, fix, or integrate. Carries the reviewer prompts + `engineering-principles.md` |
| `skills/flow-interactive/` | `/flow-interactive` | Conversational session: one invocation is one change, one Jira issue and one session worktree, and a stream of requests the main session coordinates — it looks at each live, records, dispatches and reports, and one pair-judged `operator-asked` subagent per code request implements it test-first, verifies it with the project's lint and targeted tests, the coordinator reviews it with the panel the decider picks (at most two reviewers), it lands it by merge and push, reinstalls and, when it touches `ui paths`, checks the live page — until an explicit stop runs one self-review pass, cleanup and `FINISHED`. Every request is recorded in flowd; no spectre artifacts |
| `skills/flow-learn-quiz/` | `/flow-learn-quiz` | Teacher mode, only when asked — restates, checklists and quizzes you (AskUserQuestion) on a change until you show you understand it. Standalone, not a pipeline stage |
| `skills/flow-self-review/` | *(run by the pipeline)* | Runs a change's self-review pass, a one-shot dispatch — inside `/flow`'s integrate and `/flow-interactive`'s stop, or standalone from the context bundle flowd saved at cleanup; read-only: files at most three high-impact findings in the flow store, fixes and lands nothing. Standalone, not a pipeline stage |
| `skills/flow-contracts/` | *(on demand)* | The core contract (`core.md` — **load first** for `/flow`: states, transitions, the state record, project configuration, Jira and operator prompts) and `workspace.md` when a run needs a worktree's own database, cache index, bucket or ports. Load the one file you need; a contract's or a skill's reasoning lives in `docs/rationale/` |

### Superpowers general skills

The Superpowers plugin provides general-purpose workflow skills (brainstorming, TDD,
subagent-driven-development, etc.). These are referenced by the `/flow` skill above.

Install it per `<agents repo>/README.md`'s Claude Code section.

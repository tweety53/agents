# State file — rationale

This file is the reasoning behind `skills/flow-contracts/core.md`.
**A `/flow*` run never loads it — appendices are for whoever edits a contract.**

## state-file.md — The name

**"State file" is this contract's name, not a live artifact any command opens.** The record lives in flowd's store alone.

## state-file.md — Physical path resolution

`reappearing one level down`.

## state-file.md — `artifactUrl`

`artifactUrl` is kept in the record rather than dropped so a change created while it was still written, whose `artifactUrl` is still populated, is not read as malformed.

## state-file.md — Planning effort

`planningEffort` and `models` are retired fields: no run writes or reads them, and a level recorded on a change created
before the question was retired governs nothing.

**No gate is ever switched off.** Brainstorming runs, the design approval gate holds,
writing-plans runs, and `tasks.md` is never left a thin scaffold.

## state-file.md — The record

**This record carries no human confirmation and no fix origin.** No command observes whether the
human ran the apps, so nothing could honestly confirm that a human reviewed the work. And a fix
never moves the state, so there is no origin state for a fix to return to.

## state-file.md — Nothing is seeded

Nothing is imported into the store from history. A change with no record in the store has none
until a command writes one.

## state-file.md — An unreachable flowd stops the run

The CLI once journalled every write it could not deliver and flowd replayed the journal later. A
loud exit 1 replaced it: flowd runs on the same machine and restarts in seconds, while the journal,
its replay engine and the reconciliation of replayed ends against live rows cost more code than
every other record path, and a journalled write was invisible to every read until replay — a run
continued on state nobody could see.

## state-file.md — A record that omits a legacy field

Without this exception, `state get` would hand back a record it treats as
malformed for every change written before these fields existed — a spurious report against a
value nobody had the chance to set.

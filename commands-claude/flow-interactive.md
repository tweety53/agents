---
model: opus
description: Conversational /flow session — each request is implemented by one subagent, verified, landed by merge and push and, for UI, checked on the live page, until an explicit stop self-reviews, cleans up and finishes
---

Use the **flow-interactive** skill (installed globally; let the harness resolve it by name) and
follow it exactly: one invocation is one change, one Jira issue and one worktree.

**Input:** empty, a first request, a Jira key, or the name of an open interactive session, from
`$ARGUMENTS` or the conversation — no flags. A key or name of an open session resumes it.

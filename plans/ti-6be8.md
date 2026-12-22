---
ticket: ti-6be8
concepts: [claude-plugin]
new_concepts: []
paths:
  - plugin/skills/tix-correct/SKILL.md
  - plans/ti-6be8.md
contracts_changed: []
acceptance:
  - plugin/skills/tix-correct/SKILL.md runs `tix events --kind reject --kind reopen --since 60d --json --compact`
  - the skill reports "Nothing to propose" when no group has two or more distinct tickets
  - the skill requires each proposal to cite at least two ticket ids with quoted reasons
  - the skill orders structures architecture, types, lint, test, documentation and names the file where each would live
  - the skill states it makes no edits and runs no tix add until the user accepts a proposal
  - the plan records a worked example from real tix events output
tests: []
decisions: []
epic:
---

Markdown only, about 130 lines (skill ~70, plan with example ~60). No Go code.
Matches the `plugin/skills/<name>/SKILL.md` layout of `blast-radius`.

## Example run

Real output on this repo, 2026-12-22:

```
$ tix events --kind reject --kind reopen --since 60d --json --compact
[{"ticket":"ti-0365","project":"tix","kind":"reopen","reason":"tix no longer finds worktrees, branches, and plan files named with the ticket's legacy number.","at":"2026-11-27T16:59:17Z","tier":"0"}]
```

One ticket, so no group reaches two tickets. The skill reports:

```
Nothing to propose: no mistake repeats across two or more tickets.
```

Shape of a proposal once a second ticket matches (illustrative, the second
reason is invented):

```
Mistake:   Worktree, branch, or plan file named with the wrong ticket identifier
Evidence:  ti-0365: "tix no longer finds worktrees, branches, and plan files named with the ticket's legacy number."
           ti-XXXX: "<second quoted reason>"
Structure: lint
Where:     internal/tix/check.go
Change:    Fail `tix check` when the worktree directory name differs from the ticket key-id, naming the expected `<key>-<id>`.
Why not earlier: the name is chosen by the agent from free text, so no type or architecture change removes the choice.
```

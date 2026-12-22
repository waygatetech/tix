---
ticket: ti-cb22
concepts: [claude-plugin]
new_concepts: []
paths:
  - plugin/skills/blast-radius/SKILL.md
  - plugin/skills/next-ticket/SKILL.md
  - plans/ti-cb22.md
contracts_changed: []
acceptance:
  - plugin/skills/blast-radius/SKILL.md requires its report to name the checked fact, the command run, and the command output
  - the skill states it is read-only and fixes nothing
  - next-ticket step 10 runs blast-radius only when contracts_changed is non-empty or the diff touches a signal in .claude/hooks/blast-radius-signals.md
  - next-ticket step 10 states that a ticket with empty contracts_changed and no signal match skips the check
  - the plan records one example run showing fact, command, and output
tests: []
decisions: []
epic:
---

Markdown only, about 160 lines (skill ~90, next-ticket edit ~20, example run ~50).
No Go code, no changes to the plan hook, `tix check`, or `vet review`.

The skill (`/blast-radius`, model-invocable so next-ticket can call it) takes the
diff against the default branch, lists callers and consumers of each changed
symbol, file format, or contract, picks the single fact the change is safe
because of, and proves it with a command or focused test. It never edits files.
Report format: `Fact`, `Command`, `Output`, `Verdict`.

Step 10 of next-ticket gets one conditional bullet: run `blast-radius` before
commit when `contracts_changed` is non-empty or the diff touches a signal in
`.claude/hooks/blast-radius-signals.md`; otherwise skip.

## Example run

Run against this ticket's own diff (no contracts changed, so the real trigger
would skip it; run here only to record the format).

```
Fact:    Steps 10, 11, 12 of next-ticket keep their numbers, so references to
         "step 12" elsewhere (the skill's own rules) stay valid.
Command: git grep -c "^1[0-2]\. " -- plugin/skills/next-ticket/SKILL.md
Output:  plugin/skills/next-ticket/SKILL.md:3
Verdict: holds
Consumers checked: plugin/skills/next-ticket/SKILL.md:278
```

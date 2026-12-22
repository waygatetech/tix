---
name: tix-reflect
description: "Compare one ticket's recorded history with the next-ticket steps and propose edits, as diffs, for steps that were skipped, contradicted, or caused rework. Proposals only."
argument-hint: "<key>-<id>"
---

Find where the workflow skills failed one ticket and propose the edit that would
have helped. This skill is read-only: it edits no file, changes no ticket, and
runs no `tix add`. The user chooses which proposals to apply.

## Steps

1. Take the ticket id from `$ARGUMENTS`. If there is none, ask for one and stop.

2. Load the evidence, using tix data only. Do not read session transcripts.

   ```
   tix show <key>-<id> --events
   tix show <key>-<id> --json --compact
   ```

   Handoff notes are the `note` events. Read the plan at `plan.path`. If that
   file is gone (a removed worktree, another machine), read
   `plans/<key>-<id>.md`. If a reopen rewrote the plan, read the earlier version
   with `git log -p -- plans/<key>-<id>.md`. If there is no plan, say so.

3. Read `${CLAUDE_PLUGIN_ROOT}/skills/next-ticket/SKILL.md`.

4. Compare what happened with the steps and standing rules. Look for:

   - `reject` and `reopen` events. Each one must produce a finding that names the
     step it relates to and quotes the reason. If no step covers it, say
     `no step covers this` and propose where one belongs.
   - failed `done_attempt` events, with their `stage`.
   - repeated `plan` or `approve` events that show a plan was redone.
   - steps skipped or contradicted: the events, notes, or plan show something
     other than what the step says.

   A step that leaves no trace in tix data is not evidence that it was skipped.
   Report only what you can quote. A skill may have changed since the ticket ran,
   so if its current text already prevents the problem, drop the finding, except
   for a reject or reopen, which you report as `already covered` with no diff.

5. For each finding, propose one edit to one named skill. Prefer changing or
   deleting an existing sentence over adding a rule.

6. Rank by the cost of the rework: reopen, then reject, then failed
   `done_attempt`, then a redone plan, then a skipped step with no visible cost.
   Report at most five findings and drop the rest. Never pad the list.

7. Report one block per finding, then stop and ask which to apply.

   ````
   Finding:  <one line>
   Step:     next-ticket step <n> | standing rules | no step covers this
   Evidence: <event time and kind>: "<quoted text>"
   Cost:     <what was redone>
   Skill:    <path to the one skill to edit>
   ```diff
   <unified diff against that skill's current text>
   ```
   ````

   If nothing qualifies, report `Nothing to propose for <key>-<id>.`

## Worked example

`/tix-reflect ti-1034`. The events include:

```
2026-11-27T16:28:12Z note    "... (3) legacy-numbered worktrees (ti-852) not matched after migration. ..."
2026-11-27T16:29:29Z approve {"tier":2}
2026-11-27T16:42:07Z done
2026-11-27T16:59:17Z reopen  "tix no longer finds worktrees, branches, and plan files named with the ticket's legacy number."
```

The first version of the plan has `decisions: []`, so the limitation reached a
handoff note and not the list of choices to rule on. The report:

````
Finding:  A known breakage was noted in a handoff but not listed as a decision
Step:     next-ticket step 6
Evidence: 2026-11-27T16:28:12Z note: "legacy-numbered worktrees (ti-852) not matched after migration"
          2026-11-27T16:59:17Z reopen: "tix no longer finds worktrees, branches, and plan files named with the ticket's legacy number."
Cost:     reopened 17 minutes after done; second commit touching 8 files
Skill:    plugin/skills/next-ticket/SKILL.md
```diff
    overrides a prior decision. Use 1-3 entries. If none genuinely
    exist, leave it empty. Do not invent decisions to look thorough.
+   Behavior the change is known to break is a decision. List it here;
+   a handoff note alone does not get a ruling.
```
````

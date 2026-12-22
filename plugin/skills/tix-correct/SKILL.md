---
name: tix-correct
description: "Read recent tix reject and reopen reasons, find mistakes repeated across two or more tickets, and propose the cheapest structure that makes each impossible. Proposals only."
argument-hint: "[--project <project>] [--since <window>]"
---

Find mistakes agents keep repeating and propose rules that make them impossible.
The evidence is the reasons the user gave when rejecting a plan or reopening a
done ticket. This skill is read-only: it changes nothing and runs no `tix add`
until the user accepts a proposal.

## Steps

1. Load the evidence.

   ```
   tix events --kind reject --kind reopen --since 60d --json --compact
   ```

   Add `--project <project>` when `$ARGUMENTS` names one, and use its `--since`
   window instead of `60d` when given. Each event has `ticket`, `kind`,
   `reason`, and `at`.

2. Group the reasons into repeated mistakes. Two events belong together when a
   single rule would have prevented both, even if the wording differs
   (for example "wrong worktree name" and "plan file named with the project").
   Count distinct tickets per group, not events: a ticket rejected twice for the
   same thing counts once.

3. Drop every group with fewer than two tickets. If no group remains, report
   `Nothing to propose: no mistake repeats across two or more tickets.`
   and stop. Do not propose from a single ticket.

4. For each remaining group, pick the cheapest structure that makes the mistake
   impossible, trying these in order and stopping at the first that works:

   1. Architecture: change how the code or workflow is shaped so the mistake has
      no way to occur (remove the choice, derive the value, merge two steps).
   2. Types: make the wrong value unrepresentable (a named type, an enum, a
      required field).
   3. Lint: a check whose failure message names the fix. Put it where the check
      already runs: the plan hook, `tix check`, or `.vet.yaml`.
   4. Test: a focused test that fails on the mistake.
   5. Documentation: a rule in a skill, `CLAUDE.md`, or `plugin/skills/`. Use
      this only when nothing above can work, and say why.

   Name the file where the structure would live.

5. Report one block per proposal, and nothing else:

   ```
   Mistake:   <one line>
   Evidence:  <ticket-id>: "<quoted reason>"
              <ticket-id>: "<quoted reason>"
   Structure: architecture | types | lint | test | documentation
   Where:     <path>
   Change:    <what would be added or changed, in two or three lines>
   Why not earlier: <for lint or below, why each earlier option does not fit>
   ```

   Every proposal cites at least two ticket ids, each with its reason quoted
   verbatim. A proposal without two quoted reasons is not reported.

6. Stop and ask the user which proposals to accept. For each accepted one, file
   it as a tix ticket (`tix add`, or `tix add-batch` for several, following the
   sizing limits in `next-ticket` step 6). Do not apply any proposal, and do not
   edit the plan hook or `tix check` from this skill.

---
name: ticket
description: "Claim a specific tix ticket by ID, then run the full next-ticket workflow on it: worktree, scoped plan, implementation, and done."
argument-hint: "<key>-<id>"
model: ${user_config.ticketModel}
---

Work on the ticket named in $ARGUMENTS. If no ID was given, ask for one and
stop. If the user wants whichever ticket is next, that is `/next-ticket`.

1. `tix show <id> --json --compact`

   Act on `status`:
   - `open`: continue to step 2.
   - `in_progress`: this may be another session's work. Report it, along with
     any handoff notes from `tix show <id> --events`, and ask before resuming. If the user says to resume,
     skip step 2.
   - anything else (`blocked`, `done`, `deferred`, `wontfix`): report the status
     and any `blocked_by` tickets, then stop. Do not change the status unless
     the user asks.

2. `tix edit <id> --status in_progress`

   This is the claim. `tix claim` enforces the active-work cap, and the user
   named this ticket, so it deliberately skips the cap and the priority order.

3. Print the ticket title for the user to view.

4. Load the `next-ticket` skill from this plugin with the Skill tool. Follow its standing rules, then
   its steps from step 3 (the worktree) through the end, using this ticket and
   its `project`. Its steps 1 and 2 are already done.

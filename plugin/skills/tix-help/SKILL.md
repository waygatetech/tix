---
name: tix-help
description: "Find the right tix workflow skill or command: next ticket, a specific ticket, a parallel wave, or stuck and reopened work."
---

Match the user's intent, then name the one skill or command to use.

| Intent | Use |
| --- | --- |
| Work the next ticket | `/next-ticket [project]` |
| Work a specific ticket | `/ticket <key>-<id>` |
| Run several tickets in parallel | `/next-tickets [project] [N]` |
| See what waits on a human review | `tix queue` |
| Find tickets stuck in a status | `tix stale` |
| Hand off unfinished work | `tix note <key>-<id> --body-file PATH` |
| Plan was wrong or rejected | `tix reject <key>-<id> --reason "..."` |
| A done ticket turned out broken | `tix reopen <key>-<id> --reason "..."` |
| Draft several tickets | `tix add-batch --file PATH --dry-run` |
| Improve the skills from one ticket's history | `/tix-reflect <key>-<id>` |

For the agent workflow rules, run `tix best-practices`. For the ticket template and the rules drafts are checked against, run `tix rules`.

Skills in this plugin: `next-ticket`, `ticket`, `next-tickets`, `tix-help`, `tix-reflect`.

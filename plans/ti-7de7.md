---
ticket: ti-7de7
concepts: [tickets]
new_concepts: []
paths:
  - internal/tix/commands.go
  - internal/tix/autoclose_test.go
  - e2e.sh
  - plans/ti-7de7.md
contracts_changed:
  - "behavior: a parent no longer auto-closes if it was claimed without an approved plan, or if its plan is awaiting review or changed on disk"
  - "events: a held parent gets a note event saying why"
acceptance:
  - A claimed parent with no plan stays open when its last child closes, whether claimed through claim or edit --status in_progress
  - A parent with an approved, unchanged plan closes with its last child
  - A never-claimed parent with no plan closes with its last child
  - A parent whose plan is awaiting review, or changed on disk since indexing, stays open even if never claimed
  - A held parent gets a note event and a stderr line giving the reason, and its own parent is not closed
tests: [internal/tix/autoclose_test.go]
decisions: []
epic:
---

In closeTicket's parent loop, check each parent before closing it. Stop at the
first parent that is held, which leaves everything above it open.

- Claimed means a `claim` event exists, or the status is in_progress (`tix edit`
  records no claim event).
- A parent with a plan must match its approval hash and not be awaiting review.
  A claimed parent also needs that plan approved. The check is read-only: it does
  not revoke or re-index.
- If the indexed plan path is gone (planned in a worktree since removed), read
  the main checkout's default plan path. The same hash must still match.
- The database has one connection, so default paths are resolved before the
  transaction starts.

Known gap: a parent claimed with `edit` and then set back to open leaves no
trace, and counts as never claimed.

Estimate: about 180 lines including tests.

---
ticket: ti-37fe
concepts: [agent-guidance]
new_concepts: []
paths:
  - cmd/init_agent.go
contracts_changed: []
acceptance:
  - The proposed skill text has separate steps for splitting a top-level ticket (it becomes the epic) and splitting a child (it does not), and no child step tells the ticket to act as an epic.
  - The child steps end with tix done on the split ticket after the split is approved, the siblings are filed under the existing epic, and the plan is merged, so its leases are released.
  - The child steps tell sibling plans and bodies to point at the split plan and its rulings, and never to set epic to the split ticket.
  - The child steps do not make siblings depend on the split ticket unless it is done before they are claimed.
  - tix init-agent output states the same child-split flow as the skill.
  - Brian's ruling on approval inheritance is recorded in this plan.
tests: []
decisions:
  - q: Should siblings of a split child inherit approval from the approved split plan?
    options:
      - No code. Each sibling is tiered on its own, and its body links the split plan's rulings so review is quick.
      - Add tix code so a sibling can name the approved split plan and inherit it. Filed as a separate ticket.
    recommend: No code.
    ruling: No code (Brian, 2026-12-08). Each sibling is tiered on its own.
    why: ti-a5e3 ruled out nested epics and ancestor lease chains, and inheritance would need a second kind of epic link. Re-review of the same rulings is a small cost against that.
  - q: May I edit ~/.claude/skills/next-ticket/SKILL.md, which is outside this repo?
    options:
      - Yes, edit step 6 myself after approval.
      - No, put the proposed text in the ticket note and Brian applies it.
    recommend: Yes.
    ruling: Yes, edit it (Brian, 2026-12-08).
    why: The ticket asks to fix the skill, but also says to ask first, and a hook blocks writes outside the repo.
---

Only `cmd/init_agent.go` is in the repo. Line 75 of the workflow section says
to split a child by filing siblings under the same epic. Extend it with how the
split ticket ends: file the siblings, merge the split plan, run `tix done` on
the split ticket so its leases release, and have each sibling plan point at the
split plan instead of setting `epic:` to it.

Proposed replacement for step 6 of the skill, from the "Over about 500 lines"
paragraph through the epic bullets:

- Split a top-level ticket (no parent): it becomes the epic. Keep the current
  bullets (epic plan, children listed, approval, `tix add --parent <this
  ticket>`, commit, note, stop, no `tix done`; it closes with its last child).
- Split a child (it has a parent): it does not become an epic.
  - Write an ordinary plan listing the siblings in order: title, scope,
    estimate under 500, dependencies. Keep schema and backend work apart from
    new screens.
  - Run step 7 and ask for approval of the split and any decisions.
  - Once approved, `tix add --parent <the existing epic>` for each sibling.
    Each body stands alone and points at `plans/<key>-<id>.md` for the split
    and its rulings. Do not set `epic:` to the split ticket. Siblings depend
    on each other with `--depends-on`, never on the split ticket.
  - Commit the plan, leave a `tix note`, merge it as in step 12, then run
    `tix done` on the split ticket. That releases its leases so the siblings'
    plans can take them. Then stop and tell the user to `/clear` and
    `/next-ticket` for each sibling.

Estimate: under 40 lines changed in the repo, plus the skill edit if approved.

---
ticket: ti-f28d
concepts: [done-hook, projects, schema, tickets]
new_concepts: []
paths:
  - internal/tix/changes.go
  - internal/tix/changes_test.go
  - internal/tix/done.go
  - internal/tix/done_test.go
  - internal/tix/projects.go
  - internal/tix/projects_test.go
  - internal/tix/db.go
  - internal/tix/commands.go
  - internal/tix/base_test.go
  - internal/tix/audit_test.go
  - .vet/locks/ti-f28d.json
  - cmd/close.go
  - cmd/projects.go
  - mcp/server_test.go
  - e2e.sh
  - README.md
  - plans/ti-f28d.md
contracts_changed:
  - "schema: projects gains gates_required, default off (appended migration)"
  - "CLI: new tix close <id> --no-change; new tix projects set-gates <name> required|optional"
  - "behavior: done fails for a changed or unverifiable ticket with no indexed plan"
  - "behavior: edit --status done is refused (CLI, web, MCP)"
  - "events: edit --status in_progress records a claim event with its base commit"
acceptance:
  - "a claimed ticket with a commit, a modified file, or an untracked file and no plan: done fails and names tix plan"
  - "close --no-change refuses a ticket with a commit or uncommitted change since claim, listing what it found"
  - "close --no-change closes a claimed ticket with an unchanged tree, without running hooks"
  - "close --no-change still succeeds after another ticket's branch is merged into the default branch"
  - "in a gates-required project with no done-hook or no plan-hook, done fails and names the missing hook path"
  - "a planned, approved ticket closes with done as before"
  - "edit --status done is refused and names tix done and tix close --no-change"
  - "tickets already done are not modified by the migration"
tests:
  - internal/tix/changes_test.go
decisions:
  - q: "What counts as a change since claim?"
    options:
      - "The ticket's own work: uncommitted and untracked files in its checkout, plus non-merge first-parent commits since claim on its HEAD, its <key>-<id> branch, and the default branch"
      - "Everything in the tree since the claim commit, including other tickets' merges"
    recommend: "The ticket's own work"
    why: "Counting other merges would make close --no-change fail whenever another session merges, with no way out. It differs from the check ruling in ti-1981, which stays as is. Gap: work merged from a differently named or already deleted branch is not seen."
  - q: "How is a ticket in a git repo with no recorded claim commit treated?"
    options:
      - "Fail closed: it needs a plan; edit --status in_progress also starts recording the commit"
      - "Treat it as unchanged"
    recommend: "Fail closed"
    why: "/ticket claims with edit, which records no commit today, so treating it as unchanged lets every such ticket skip the gate."
  - q: "Refuse edit --status done here (amendment 1 section 2.3 rule 5)?"
    options:
      - "Yes, refuse it"
      - "No, leave it for another ticket"
    recommend: "Yes"
    why: "Without it a changed, unplanned tree can still be closed. No open ticket covers it."
---

Approach:

- `changes.go`: list a ticket's changes since its claim commit, as decided above.
  `.worktrees/` and `.tix/check-exempt` patterns are ignored. A project with no
  git repo has nothing to detect and passes `done` as today.
- `done.go`: with no indexed plan, fail if there are changes or the base is
  unverifiable. In a gates-required project, fail if either hook is missing.
  `CloseNoChange` requires a verified empty change list, then closes through
  `closeTicket`. It refuses non-git projects and done tickets.
- `projects.go`, `db.go`, `cmd/projects.go`: the gates setting.
- `commands.go`: claim event on edit to in_progress; refuse edit to done.
- Existing tests that set done through edit switch to another close path.

`ti-7de7` is in progress and also edits `commands.go` (the parent auto-close
loop) and `e2e.sh`. Different functions; whichever merges second may need a
small conflict fix.

Estimate: about 450 lines including tests.

Rulings (Brian, 2026-12-23): count only the ticket's own work; no recorded
claim commit fails closed and edit to in_progress records one; refuse
edit --status done. Plan approved.

Amendment during implementation: `internal/tix/audit_test.go` joins the paths,
because it closed unplanned tickets in a git repo. Untracked files under `.tix/`
(hooks, repo-local database) are also not changes, and check's default
exemptions (`go.mod`, `go.sum`) do not apply unless a check-exempt file lists
them.

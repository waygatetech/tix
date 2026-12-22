---
name: next-ticket
description: "Claim the next tix ticket for a project, write a scoped plan, check it against in-flight work and the concepts registry, implement within declared scope in a worktree, and delegate to sub-agents as needed with minimal token usage."
argument-hint: "[project]"
model: ${user_config.ticketModel}
---

Standing rules for the whole run:
- The user never runs tix. You run every tix command, including
  approve, reject, and reopen, but only on the user's instruction.
- When the user pushes back on a plan or on delivered work, run
  `tix reject <key>-<id> --reason "<their words>"` before addressing it.
- When the user reports a done ticket is broken, run
  `tix reopen <key>-<id> --reason "<their words>"`.
- If a command referenced below doesn't exist yet, skip that step.
- Batch independent commands and reads into one message. Every extra
  call re-reads the whole context.
- Keep output small: read line ranges, and filter test runs to failures
  and the final ok/FAIL lines.
- Model: ticket sessions should be started with `claude --model sonnet`.
  The `model: sonnet` above covers only the first turn. Waiting on a
  background agent such as scout ends that turn, and its report starts a
  new one on the session's own model, which also has to reprocess the
  whole context. If you are told mid-run that you are now a different
  model, finish the ticket, and mention this in the final report.

1. Determine project: use $ARGUMENTS if given, else infer from the
   current repo (module/binary name, or `.tix/tix.db` config if it maps
   repo-project).

2. `tix claim-next --project <project> --json --compact
   --fields id,title,body`

   If claim-next exits because the active-work cap is reached, run
   `tix queue`, report what is waiting on the user, and stop.

   Print the ticket title for the user to view.

3. Move into the ticket's worktree. Branch and directory are both
   `<key>-<id>`, under `.worktrees/` at the repo root (gitignored).

   - Prune first: `git worktree prune`. Remove any `.worktrees/*`
     whose branch is merged into the default branch and has a clean
     working tree, and delete that branch.
   - If `.worktrees/<key>-<id>` exists (reopened ticket), use it.
   - Else if branch `<key>-<id>` exists and is merged, delete it.
   - Else: `git worktree add .worktrees/<key>-<id> -b <key>-<id>
     <default-branch>`.

   Run every following step from the worktree. Never edit the main
   checkout. Use absolute paths for file tools.

4. Establish scope with minimal exploration.

   Goal: enough context to declare which concepts and paths this
   ticket touches. Not a full implementation design.

   Size it first with file lists and line counts (`git grep -l`,
   `wc -l`), not by reading code. Count what you would have to read to
   write the plan and the change, even if the ticket names the files.

   At or under about 5 files and 1,000 lines:
   - use targeted Grep/Glob/Read directly.

   Over either limit, or if you can't tell where the code lives:
   - you must use the `scout` agent before reading further. The user
     explicitly requests this spawn by running this workflow; do not
     skip it because of general advice against spawning agents.
   - give it the worktree's absolute path and a narrow question. Do not
     ask it to broadly "understand the codebase."
   - ask for relevant symbols, current behavior, constraints, and the
     exact `path:start-end` ranges you need to read. No code dumps.

   If direct reading passes the limit partway through, stop and send
   the remaining questions to scout.

   After scout reports, read only the ranges it listed, plus any code
   you are about to edit. Do not repeat its searches. If something is
   missing, ask scout a follow-up instead of exploring yourself.

5. Check for existing and in-flight work.

   - Read `concepts.yaml`. Map the ticket to existing concepts.
     If the capability already exists, extend it. Do not build a
     parallel implementation.
   - `tix list --project <project> --status open --concept <c>
     [--concept <c>...]` for each candidate concept, then the same
     with `--status in_progress`. `--status` takes one value.
     If another ticket overlaps, stop and report the overlap.
     Do not proceed until the user decides.
   - `why list --concept <c> ...` for the same concepts. Your plan
     must not contradict a listed decision. To change one, add a
     decision with `supersedes: [<id>]`; never override it silently.

6. Estimate the size, then write the plan.

   Estimate total lines changed, including tests, templates, and docs.
   Check it against `git log --shortstat` for similar merged tickets;
   estimates usually run low. Put the estimate in the plan body.

   Over about 500 lines, split it. Do not recommend keeping it as one
   ticket because the parts are only useful together: early parts can
   land switched off or without a UI. Only the user can waive this,
   except for purely mechanical or generated changes.
   Epics are one level deep: tix refuses a parent that has a parent. Check
   whether this ticket has a parent (`tix show`), then follow only the
   matching case.

   Splitting a child (it has a parent): it does not become an epic.
   - Write an ordinary plan. List the siblings in its body, in order:
     title, scope, estimate (each under 500), and dependencies. Keep
     schema and backend work separate from new screens.
   - Run step 7, and ask for approval of the split along with any
     decisions, even if the plan lands at tier 0.
   - Once approved, file the siblings as one batch (see below), each with
     `parent_id` set to the existing epic. Each body stands alone: scope,
     acceptance, the `path:start-end` ranges already found, and a pointer
     to `plans/<key>-<id>.md` for the split and its rulings. Never set
     `epic:` to this ticket. Siblings depend only on earlier siblings
     (`depends_on_indexes`), never on this ticket. Each sibling is tiered
     on its own; there is no approval inheritance from this plan.
   - Commit the plan, leave a `tix note`, and merge it as in step 12.
     Then run `tix done` on this ticket, which releases its leases so
     the siblings' plans can take them. Stop. Tell the user to run
     `/clear` and `/next-ticket` for each sibling.

   Splitting a top-level ticket (no parent): it becomes the epic.
   - Write this ticket's plan as the epic plan (see `epic` below).
   - List the proposed children in its body, in order: title, scope,
     estimate (each under 500), and dependencies. Keep schema and
     backend work separate from new screens. No child depends on a
     later one.
   - Run step 7, and ask for approval of the split along with any
     decisions, even if the plan lands at tier 0.
   - Once approved, file the children as one batch (see below), each with
     `parent_id` `<key>-<id>` and `depends_on_indexes` as listed. Each
     body must stand alone: scope, acceptance, the rulings that apply,
     the epic to name in `epic:`, and the `path:start-end` ranges already
     found.
   - Commit the epic plan on this branch, leave a `tix note`, and offer
     to merge it as in step 12. Then stop. Do not implement a child in
     this session, and do not run `tix done` on the epic; it closes with
     its last child. Tell the user to run `/clear` and `/next-ticket`
     for each child, so each starts with a small context.

   Whenever work spans more than one ticket, file the tickets in two
   phases, in both split cases above and anywhere else you create several:
   1. Outline only: a title and one-line acceptance criteria per
      ticket. Check every item against the per-ticket limits below.
      Split failures now, in the outline.
   2. Write full descriptions only for outline items that pass. Submit
      them as one batch, not repeated `tix add`: `tix add-batch --file
      PATH --dry-run`, then again without `--dry-run`.

   Per-ticket limits (rule IDs from `internal/tix/ticket-sizing.md`):
   - `estimate-over-limit`: at most 500 lines in `## Estimate`.
   - `scope-too-long`: at most 6 Scope items and 6 Acceptance items.
   - `schema-ui-mix`: no migration or endpoints in a ticket with a screen.
   - `piece-layer-split`: split schema and backend from the screen.

   When splitting a draft, give each piece `split_from_id` `<draft>`.
   Each passes on its own and depends only on earlier pieces, never on
   the draft. Backend pieces can land with no UI.

   Write the plan to `plans/<key>-<id>.md` (prefixed ticket ID).
   Always, regardless of size. The repo copy is canonical; tix only
   indexes its frontmatter.

   ```yaml
   ---
   ticket: <key>-<id>
   concepts: []           # existing concepts from concepts.yaml
   new_concepts: []       # capabilities not in the registry
   paths: []              # globs this change will write to
   contracts_changed: []  # schema, public API, events, config
   acceptance: []         # observable, testable statements of done
   tests: []              # globs for acceptance tests (if repo uses vet lock)
   decisions: []          # see below
   epic:                  # <key>-<id> of an approved epic plan, if any
   ---
   ```

   Body: a short implementation approach. A few lines for small work.

   `acceptance`: each entry is one observable behavior a test or a
   command can confirm. Not "works correctly". Required for tier 1+.

   `decisions` lists choices that need human judgment, each with
   `q`, `options`, `recommend`, `why`, and `supersedes` if it
   overrides a prior decision. Use 1-3 entries. If none genuinely
   exist, leave it empty. Do not invent decisions to look thorough.

   Declare `paths` narrowly. They are enforced at completion.

   `epic`: set it when this ticket is one step of work an approved
   epic plan already covers (usually the ticket's parent). tix
   refuses the plan unless the epic's plan is approved. A child that
   stays inside the epic's concepts, new_concepts, and
   contracts_changed, with no decisions of its own, inherits the
   approval and lands at tier 0. Leave it out otherwise.

   When breaking work into several tickets, write the epic's plan
   first: its concepts, new_concepts, contracts_changed, and
   decisions cover the whole body of work. Get it approved, then set
   `epic:` on each child plan. Do not widen a child past the epic to
   avoid review; a child that steps outside is tiered normally.

7. `tix plan <key>-<id> --file plans/<key>-<id>.md`

   Without `--file`, tix reads the plan from the main checkout's `plans/`,
   not the worktree's. Pass it on every `tix plan` run, re-runs included.

   tix parses the frontmatter, runs the project's plan hook to assign
   a tier, and acquires leases on the declared concepts.

   If blocked by a lease conflict:
   - report the conflicting ticket and owner.
   - stop. Do not retry until the user confirms.

   If the hook wrote a critique (`plans/<key>-<id>.critique.md`):
   - answer every item under `critique_responses` in the plan
     frontmatter: fix the plan, or say why the item doesn't apply.
   - re-run `tix plan` until the critique check passes.

   If blocked for review (tier 1+):
   - present the critique and your responses, the `decisions`, the
     `acceptance` criteria, and any `new_concepts` or
     `contracts_changed`. Not the whole plan.
   - for design-uncertain work, sketch 2-3 options with tradeoffs.
   - ask for the rulings and approval with AskUserQuestion instead of
     ending the turn, because this skill's model lasts one turn. Make each
     question answerable from the dialog alone.
   - record the user's rulings in the plan and re-run `tix plan`.
   - when the user approves, run `tix approve <key>-<id>`
     yourself before implementing. Never approve without their
     explicit go-ahead.

   If not blocked (tier 0): proceed without presenting the plan.

8. If the plan declares `tests` and the repo uses `vet lock`:

   - spawn a separate test-writer agent with only the ticket, the
     plan's `acceptance`, and `tests` globs. It writes tests that fail
     against the current code.
   - `vet lock --plan plans/<key>-<id>.md`.
   - from here on, do not modify locked test files. If they are
     wrong, amend the plan and re-run `tix plan`; that requires
     re-approval.

9. Implement the smallest change satisfying the acceptance criteria.

   - Keep reading small after approval too: only the ranges you will
     edit, plus one nearby example per pattern (a test, a handler, a
     template), not whole files. Do not re-read what is in context.
   - Send any lookup spanning more than about 3 files to scout, under
     the same rules as step 4.
   - If the diff passes about 750 lines with real work left, stop at a
     point that builds and ask with AskUserQuestion whether to split off
     the rest.
   - Write only within declared `paths`. If the change needs to touch
     anything else, amend the plan and re-run `tix plan` first. The
     amendment may raise the tier.
   - If `new_concepts` was approved, add them to `concepts.yaml` in
     this same change.
   - Delegate well-isolated subtasks only when doing so keeps
     substantial disposable context out of the main session.
   - Do not delegate trivial work.
   - Do not expand scope, refactor adjacent code, or fix unrelated issues.
   - For Go dependency/module/toolchain changes, trust changes produced by
     the Go toolchain. Investigate unexpected changes, but do not manually
     revert go.mod/go.sum/toolchain changes merely because they differ from
     expectations. Toolchain-managed files do not need to be in `paths`.

10. Verify efficiently while iterating.

    - run the narrowest useful build/test/check during iteration.
    - avoid repeatedly running the full suite.
    - before committing, run the `blast-radius` skill when the plan's
      `contracts_changed` is non-empty or the diff touches a signal listed in
      `.claude/hooks/blast-radius-signals.md`. When `contracts_changed` is empty
      and no signal matches, skip it. It is read-only; if its verdict is
      `fails` or `unproven`, stop and tell the user.

    Prefer, in order: static invariants, format/parse/typecheck,
    focused tests, broader tests, integration/live verification.

11. Commit on the ticket branch, then `tix done <key>-<id>`.

    The done hook runs build/vet/test in Go repos, `tix check` on the
    diff against the plan, then `vet review`: a fresh-context reviewer
    compares the plan, acceptance criteria, and diff. Any failure blocks
    completion. Give the command a long Bash timeout (10 minutes).

    If the repo's `.vet.yaml` has `review_enabled: false`, no review
    runs. Never report that one passed; say the change is unreviewed.

    If blocked:
    - scope violation: revert the out-of-scope change, or amend the
      plan and re-run `tix plan`. Never widen `paths` just to pass.
    - reviewer finding: fix the specific finding. If you believe it
      is wrong, say so to the user rather than working around it.
    - other: address the specific reason, run the narrowest check
      needed to verify the fix, retry.

12. Stop.

    Once `tix done` succeeds, do not perform additional speculative
    audits, cleanup, refactors, or verification.

    Report completion concisely, including the branch `<key>-<id>`
    to merge, then ask with AskUserQuestion whether to merge it now. If
    yes, merge locally with `--no-ff` and do not push. Leave the worktree
    in place; the next run removes it. Leases release on done.

    Stopping without done (plan not approved, lease conflict, overlap,
    unresolved failure, active-work cap, context running out): first
    leave a handoff with `tix note <key>-<id> --body-file PATH` covering
    what was done, what was decided and by whom, what's next, files
    touched, and the worktree path.

---
name: next-tickets
description: "Run a parallel wave of up to 4 tix tickets for a project: claim, plan in worktrees, one combined review gate, implement concurrently, merge serially."
argument-hint: "[project]"
---

Arguments: `<project> [N]`. N defaults to 3, max 4. Project inferred from the repo if omitted (same rule as next-ticket).

You are the orchestrator. Keep your own context small: never read implementation code yourself; workers return summaries only.

## 1. Claim the wave

Call `tix claim-next --project <project> --json --compact --fields id,title,body` up to N times, serially. claim-next already skips blocked and dependency-gated tickets. Stop early when it returns nothing.

If a claimed ticket is a pure decision ticket (no code change, e.g. "Decide: ...") or infra-only (dashboard/console work), do not spawn a worker for it. Hold it for the review in step 3.

Print the wave: id + title, one line each.

## 2. Plan in parallel

Before spawning, prune once yourself: run `git worktree prune`, then remove any `.worktrees/*` whose branch is merged into the default branch and has a clean working tree, and delete that branch. Workers must not prune, because a sibling's new worktree has no commits yet and looks merged and clean.

Spawn one worker per code ticket, all in a single message so they run concurrently. Use subagent_type general-purpose without `isolation`: each worker creates its own `.worktrees/<key>-<id>` in next-ticket step 3, the only worktree name `tix check` finds. Prompt each worker with the ticket id, title and body, plus:

> Follow the next-ticket skill steps 3-7 for this ticket only (scope, concepts check, write `plans/<key>-<id>.md`, `tix plan`). Skip the pruning in step 3; it is already done. Do not claim another ticket. Do not implement. The review gate is mine: in steps 6 and 7, do not ask the user, run `tix approve`, or file split tickets. Report a blocked plan or a proposed split instead. If `tix plan` reports a lease conflict, stop and report it. Return ONLY: ticket id, tier, the plan frontmatter (paths, concepts, new_concepts, contracts_changed, decisions), any proposed split, and a 1-3 line approach. Then wait for further instructions.

If delegation to scout/verifier is unavailable inside the worker, the worker does that step inline.

## 3. Cross-check and one review gate

Before showing the user anything:
- Compare every pair of plans. If `paths` globs overlap, or one plan's `contracts_changed` touches another's paths, that pair can't run together. Keep the higher-priority (lower number, then lower id) ticket; defer the other: return it to open in tix and tell its worker to stop.
- Lease conflicts reported by workers: defer that ticket the same way.

Then present ONE message:
- A compact table: id, title, tier, paths (abbreviated), status (go / deferred: reason).
- Below it, every `decisions` entry, `new_concepts`, and `contracts_changed`, grouped by ticket, with the worker's recommendation.
- Any held decision/infra tickets from step 1, stated as the question the user needs to answer.

Ask for approval and rulings in one go. Do not proceed until the user answers.

## 4. Implement in parallel

For each approved ticket, SendMessage to its existing worker (same worktree, context intact) with the user's rulings:

> Record these rulings in the plan and re-run `tix plan` if the plan changed. Report the result, then wait.

When a worker reports back, if its plan is blocked for review and the user approved it, run `tix approve <key>-<id>` yourself before any implementation. Never approve without the user's explicit go-ahead. Then SendMessage that worker:

> Continue next-ticket steps 8-11: implement within declared paths, verify narrowly, commit on your worktree branch, run `tix done`. Do not push. Return: ticket id, branch name, commit sha, one-line summary, or the exact blocking reason.

Send each round of messages in one turn so workers run concurrently. If tests in this repo contend for a shared database, tell each worker to run tests against its own test database name.

If a worker reports a block that needs the user (scope amendment raising the tier, a new decision), surface it immediately; let the other workers continue.

## 5. Merge serially

In priority order, for each finished branch:
1. Rebase onto current main.
2. On conflict, SendMessage the worker to resolve within its declared paths and re-verify; do not resolve it yourself.
3. Fast-forward main to the branch. Do not push.

After each merge, the next branch rebases onto the new main.

## 6. Report and stop

One short report: merged (id, title, sha), deferred (id, reason), blocked (id, reason), held decisions still open. Then ask whether to run the next wave; merges may have unblocked new tickets for claim-next. Do not start the next wave unasked.

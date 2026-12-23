---
ticket: ti-fa49
concepts: [plans, plan-check, done-hook]
new_concepts: []
paths:
  - internal/tix/plans.go
  - internal/tix/plans_test.go
  - internal/tix/done.go
  - internal/tix/done_test.go
  - internal/tix/check.go
  - internal/tix/check_test.go
  - cmd/done.go
  - cmd/check.go
  - e2e.sh
  - README.md
contracts_changed:
  - tix done refuses a plan that is awaiting_review or changed on disk (exit 3)
  - tix check fails on a plan changed on disk (exit 3)
  - cached plan review gains a hooked field, and tier 0 reviews carry a hash
acceptance:
  - tix done on an awaiting_review plan exits 3 and leaves the ticket open, with and without a done hook
  - after editing an approved plan file without re-running tix plan, tix check and tix done exit 3 and the plan is awaiting_review
  - a changed tier 0 plan is sent to the plan hook again by done; tier 0 closes, tier 1+ exits 3
  - a changed tier 0 plan that a hook tiered fails when that hook is now missing
  - a plan file missing from disk fails check and done
decisions:
  - q: What happens to a plan approved before approvals were hashed (no stored hash)?
    options: [Require re-plan and re-approval, Let it close as approved]
    recommend: Require re-plan and re-approval
    why: Its content cannot be verified, and passing it would fail open.
  - q: Should tix check also fail an unchanged plan that is awaiting_review?
    options: [No, only done fails it, Yes, check fails it too]
    recommend: No, only done fails it
    why: The ticket asks this of done only; check still fails on any changed content.
---

Estimate: about 270 lines including tests.

- plans.go: `verifyPlan(ctx, id)` rehashes the file at the indexed path with
  `approvalHash`. Match, or no plan: nothing to do. Tier 1+ mismatch: revoke the
  approval and return `ErrAwaitingReview`. Tier 0 mismatch: re-run `IndexPlan`
  on the same path, failing if a hook tiered it before and none exists now.
  `nextReview` stores the hash for tier 0 too.
- done.go: `RunDone` verifies and refuses awaiting_review before the hook or
  no-hook branch, and verifies again after a passing hook, before closing.
- check.go: `Check` calls `verifyPlan` first.
- cmd: map `ErrAwaitingReview` to exit 3.

Planless tickets are unchanged.

Rulings (Brian): require re-approval for unhashed approvals; only done fails an unchanged awaiting_review plan.

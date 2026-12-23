---
ticket: ti-bc96
concepts: [plans]
new_concepts: []
paths:
  - internal/tix/plans.go
  - internal/tix/plans_test.go
  - hooks/plan-hook
  - cmd/plan.go
  - README.md
  - plans/ti-bc96.md
contracts_changed:
  - "plan hook output: optional triggers [{code, class}]"
  - "plan frontmatter: decisions[].category"
  - "plan event data and cached review: triggers"
acceptance:
  - "The default hook emits new_concepts, contracts_changed, multiple_concepts, open_decisions and sensitive_path, each with its class, on a plan meeting that condition"
  - "open_decisions is complexity only when every decision has category technical; a missing category makes it judgment"
  - "tix plan rejects a decision category other than technical, product, security or irreversible, and a trigger with no code or a class other than complexity or judgment"
  - "A plan whose paths name a sensitive location is tier 2 with the default hook, including inside an approved epic"
  - "A custom hook returning only tier and reason still works, and its review records unclassified with class judgment"
  - "The plan event holds the triggers and the content hash"
tests: []
decisions:
  - q: When is a review recorded as unclassified (class judgment)?
    options:
      - "Hook output has no triggers key, or has none at tier 1+. A tier 0 [] means nothing fired"
      - "Any empty or missing triggers, including a clean tier 0 plan from the default hook"
    recommend: "Hook output has no triggers key, or has none at tier 1+. A tier 0 [] means nothing fired"
    why: A clean tier 0 plan has no reason to review, so marking it judgment would be noise. A tier 1+ plan with no reason still counts as judgment.
  - q: What class do the triggers other than open_decisions get?
    options:
      - "new_concepts, contracts_changed, multiple_concepts are complexity; sensitive_path is judgment"
      - "Only multiple_concepts is complexity; the rest are judgment"
    recommend: "new_concepts, contracts_changed, multiple_concepts are complexity; sensitive_path is judgment"
    why: The ticket fixes only open_decisions. The first three describe architectural size; sensitive paths are a security matter.
  - q: Where is the sensitive-path tier 2 rule enforced?
    options:
      - "Default hook only (custom hooks and projects without a hook keep their own policy)"
      - "Also a floor in tix that no hook can lower"
    recommend: "Default hook only (custom hooks and projects without a hook keep their own policy)"
    why: rfc.md puts it in the plan hook and tix leaves tier policy to hooks.
---

## Rulings (Brian, 2026-12-23)

All three decisions: the recommended option.

## Approach

About 250 lines including tests and docs.

- `plans.go`: add `Trigger{Code, Class}`, `Review.Triggers`, `Decision.Category`.
  ParsePlan validates category; runPlanHook decodes and validates triggers and
  adds `unclassified`. The plan event is already the Review, which carries the
  hash, so no migration.
- `hooks/plan-hook`: compute triggers. Sensitive check runs before the epic
  rule. An inherited plan with no sensitive path stays tier 0 with `[]`.
- Sensitive match is on the declared `paths` text: a `migrations`, `auth`,
  `.github`, `.tix` or `.claude` path segment, or a `.vet.yaml`, `AGENTS.md` or
  `CLAUDE.md` file name.

## Limits

- A broad glob such as `internal/**` or `**` does not match, although it could
  cover a sensitive file. `tix check` does not look for that either.
- This repo keeps migrations in `internal/tix/db.go`, which the ticket's globs
  do not cover.
- An installed copy of the hook (`~/.tix/plan-hook`) is not updated by this
  change.

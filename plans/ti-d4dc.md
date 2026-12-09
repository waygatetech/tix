---
ticket: ti-d4dc
concepts: [workflow-metrics]
new_concepts: []
paths:
  - plans/ti-d4dc.md
  - internal/tix/stats.go
  - internal/tix/stats_test.go
  - cmd/stats.go
contracts_changed:
  - "tix stats --json total gains filed, splits, and split_rate fields; text output gains a split line"
acceptance:
  - "BuildStats on a project with two split-off tickets among four filed in the window reports Total.Filed 4, Total.Splits 2, Total.SplitRate 0.5."
  - "A project with no split tickets reports Splits 0 and SplitRate 0 with no error."
  - "Without a project filter the counts cover all projects; with one they cover only that project; tickets filed before --since are excluded."
  - "tix stats text output prints a split line with count, filed, and rate; --json includes filed, splits, and split_rate."
  - "`go test ./...` passes."
tests: []
decisions: []
---

Estimate: ~100 lines including tests.

There is no create event, so filed and split counts come from the `tickets`
table (`created_at >= since`, `split_from IS NOT NULL`, project-filtered), not
from the event fold. Add `loadSplitCounts(project, since)` in `stats.go`, call
it in `BuildStats`, and set `Filed`, `Splits`, `SplitRate` (via `ratio`) on
`Total` only. Per-group rows (tier/concept/week) are left alone. Print one
`splits: N of M filed (X%)` line in `printStats`, after the breakdowns. Add
table-driven cases to `stats_test.go`.

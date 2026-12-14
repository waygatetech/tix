# Ticket sizing rubric

This is the single source of truth for when a ticket is too big and must be split.
Check a draft against every rule before filing it. A draft that fails any rule is
split, not shipped as one ticket.

Rules marked **tix** are enforced when a ticket is submitted: `tix add`, `tix_add`, and
`tix_add_batch` reject a draft that breaks one (see `internal/tix/sizing.go`). The
rejection names the rule, the observed value against the limit, and how to split. A batch
is checked up front and rejected whole, with every failing ticket listed.
`estimate-missing` only warns, because a missing estimate says nothing about size.
Rules marked **process** are not machine-checked; the author checks them by hand.

## Draft rules

Each rule is a yes/no check on the ticket body. "Item" means a line in the section
whose first non-space character is `-` or `*`, nested bullets included.

| ID | Rule | Pass condition | Enforced by |
|----|------|----------------|-------------|
| `estimate-missing` | Estimate section exists | The body has a `## Estimate` heading. | tix |
| `estimate-over-limit` | Estimate is within the line budget | The first `<N> lines` or `<N> changed lines` in the Estimate section has N <= 500. Commas in N are allowed (`1,200 lines`). | tix |
| `scope-too-long` (Scope) | Scope is short enough | The `## Scope` section has <= 6 items. | tix |
| `scope-too-long` (Acceptance) | Acceptance list is short enough | The `## Acceptance criteria` section has <= 6 items. | tix |
| `schema-ui-mix` | One layer per ticket | The `## Scope` section does not contain both a schema term and a UI term. Schema terms: `migration`, `schema`, `endpoint`, `api`. UI terms: `screen`, `page`, `view`, `component`. Match whole words, case-insensitive, plural allowed. | tix |
| `estimate-counts-everything` | Estimate is honest | The number includes tests, templates, and docs, not only production code. | process |
| `estimate-calibrated` | Estimate is checked against history | The author compared it with `git log --shortstat` for a similar merged ticket. Estimates run low, so if the history says the real number is higher, use that. | process |

## Rules for the pieces of a split

When a rule above fails, split the ticket. Each piece must satisfy all of these:

| ID | Rule | Pass condition |
|----|------|----------------|
| `piece-passes-draft-rules` | Every piece is itself sized | Each piece passes every draft rule above on its own. |
| `piece-standalone` | Every piece stands alone | Each body has its own scope, acceptance criteria, and the `path:start-end` ranges already found. It does not rely on reading the parent. |
| `piece-layer-split` | Layers stay apart | Schema and backend work is in different pieces from new UI screens. |
| `piece-deps-forward-only` | Dependencies point backward | Each `--depends-on` names a piece that is earlier in the order. No piece depends on a later piece. |
| `piece-no-parent-dep` | Pieces do not wait on the original | No piece depends on the ticket that was split. |
| `piece-split-from` | Provenance is recorded | Each piece is added with `--split-from <split ticket>`. |
| `piece-parentage` | Epic shape is respected | A split top-level ticket becomes the epic and the pieces are its children. A split child is not made an epic; its pieces are siblings under the existing epic. |
| `piece-no-merge-back` | Parts are not re-bundled | "The parts are only useful together" is not a reason to keep one ticket. Early pieces land switched off or without a UI. |

## Waiver

- Only the user can waive a failed rule, and only in chat.
- The one exception is a purely mechanical or generated change, which the author may
  keep as one ticket if the Estimate section says it is mechanical or generated.

## Not enforced

These are not criteria tix or the skill apply today, so they are not rules here:
a maximum file or package count, a title that avoids "and", and an
independently-testable check beyond having acceptance criteria. Add them here first
if they should become rules.

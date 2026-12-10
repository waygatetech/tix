---
ticket: ti-a8b4
concepts: [ticket-ids]
new_concepts: []
paths:
  - plans/ti-a8b4.md
  - internal/tix/ids.go
  - internal/tix/ids_test.go
contracts_changed:
  - "Ticket refs: an all-digit ref with a leading zero (\"0179\") resolves only as a hex prefix, never as a legacy number; a <key>- prefix limits matching to that key's project."
acceptance:
  - "ResolveRef(\"on-0179\") returns the on ticket whose UUID starts 0179 when a ticket in another project has legacy_id 179."
  - "ResolveRef(\"0179\") never matches a ticket by legacy_id 179; it resolves as a hex prefix only."
  - "ResolveRef(\"<key>-<hex>\") ignores hex-prefix and legacy matches in other projects, so a ref ambiguous across projects resolves within its own project."
  - "A ref whose key names the wrong project still fails with the 'belongs to project' error naming the real project."
  - "ShortIDMap lengthens an all-digit short id that equals some ticket's legacy number, so every displayed id resolves back to its ticket with ResolveRef (checked by a test over a fixture with such a collision)."
  - "`go test ./...` passes."
tests: []
decisions: []
---

Estimate: ~60 lines including tests.

In `ResolveRef`: only treat the body as a legacy number when it is all digits
and does not start with `0`. When a key is given, keep only matches whose
project's prefix equals the key; if none remain but exactly one ticket matched
elsewhere, return the existing "belongs to project" error.

In `ShortIDs`, take a set of legacy numbers (as strings). After computing an
id's short form, extend it one hex character at a time while it is all digits,
has no leading zero, and is in that set. `ShortIDMap` loads `legacy_id`
alongside `id`. Table-driven cases in `ids_test.go` for each acceptance line,
including a round-trip check over every displayed id.

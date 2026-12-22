---
ticket: ti-34d7c
concepts: [claude-plugin]
new_concepts: []
paths: [plugin/agents/test-writer.md, plugin/README.md, plans/ti-34d7c.md]
contracts_changed: []
acceptance:
  - "plugin/agents/test-writer.md exists and `claude plugin validate plugin/` passes"
  - "The agent text states: prefer no new test over a bad one"
  - "The agent text states: a test that passes when every imported function returns nothing is worthless"
  - "The agent text keeps the rule against modifying the implementation"
tests: []
decisions: []
epic:
---

Copy the user-level `test-writer` agent into the plugin, append two short
guidance paragraphs, and list the agent in `plugin/README.md`.

## Estimate

About 20 changed lines. Under 500.

---
ticket: ti-c9ec
concepts: [claude-plugin]
new_concepts: []
paths:
  - plugin/agents/comment-reviewer.md
  - plugin/skills/no-comments/**
  - plugin/README.md
  - plans/ti-c9ec.md
contracts_changed: []
acceptance:
  - plugin/agents/comment-reviewer.md frontmatter lists only Read, Grep, Glob in tools
  - the agent flags narration, banner, and commented-out code in the fixture and keeps the godoc comment, per the fixture's expected report
  - plugin/skills/no-comments/SKILL.md sets disable-model-invocation true
  - the skill's default scope with no arguments is the diff against the default branch
  - plugin/README.md lists /no-comments and the comment-reviewer agent
  - claude plugin validate plugin/ passes
tests: []
decisions: []
epic:
---

Markdown only, about 190 lines (agent ~60, skill ~70, README ~10, fixture and
expected report ~50). The agent is read-only (Read, Grep, Glob), model haiku,
report-only, with the Go keep-list. The skill is typed-only, defaults to
`git diff <default-branch>...HEAD`, spawns the agent, deletes accepted
findings, reports open ones. Fixture lives in `plugin/skills/no-comments/testdata/` (testdata keeps it out of `go build ./...`).

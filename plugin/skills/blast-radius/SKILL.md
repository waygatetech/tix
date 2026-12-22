---
name: blast-radius
description: "Before commit, find what a change could break elsewhere and prove the one fact it is safe because of by running a command or focused test. Read-only."
argument-hint: "[file or path ...]"
---

Check the blast radius of a change. This skill is read-only: it reports a fact,
a command, and its output. It fixes nothing and edits no files.

## When to run

Run it before commit when the ticket plan's `contracts_changed` is non-empty, or
the diff touches a signal listed in `.claude/hooks/blast-radius-signals.md`.
Skip it otherwise.

## Steps

1. Pick the scope.
   - With no `$ARGUMENTS`: the diff against the default branch,
     `git diff <default-branch>...HEAD` plus uncommitted changes
     (`git diff HEAD`). Find the default branch with
     `git symbolic-ref --short refs/remotes/origin/HEAD`, falling back to
     `main`.
   - With arguments: those files or paths.

2. List what changed that others can depend on: exported symbols, function
   signatures, CLI flags and output, file or database formats, config keys,
   events, and anything named in `contracts_changed`. Stay at this level; do not
   read unrelated code.

3. For each, list its callers and consumers with `git grep` (or LSP references
   when available). Include tests, scripts such as `e2e.sh`, docs, and other
   skills or plugins that name it. Record `path:line` for each.

4. Pick the one fact the change is safe because of. Prefer the fact whose
   failure would hurt most, stated so a command can confirm it, for example
   "no caller outside `internal/tix` reads the removed field" or "existing
   databases still open after the migration".

5. Prove it by running the cheapest command that could disprove it: a
   `git grep` count, a compile, or a focused test. Do not run the full suite.
   If no command can prove it, say so and name what would.

6. Report exactly this, and nothing else:

   ```
   Fact:    <the single claim the change is safe because of>
   Command: <the exact command run>
   Output:  <the command's output, trimmed to the lines that matter>
   Verdict: holds | fails | unproven
   Consumers checked: <path:line, ...>
   ```

   On `fails` or `unproven`, stop and hand the report to the caller. Do not fix
   the code, widen the plan, or retry with a weaker fact.

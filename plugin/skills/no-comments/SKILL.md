---
name: no-comments
description: "Remove narration, banners, commented-out code, and workaround sermons from Go comments in a diff or file list."
argument-hint: "[file or path ...]"
disable-model-invocation: true
---

Clean up Go comments. This runs only when the user types `/no-comments`.

1. Pick the scope.
   - With no `$ARGUMENTS`: the diff against the default branch,
     `git diff <default-branch>...HEAD` plus uncommitted changes
     (`git diff HEAD`), plus untracked files from
     `git ls-files --others --exclude-standard`. Find the default branch with
     `git symbolic-ref --short refs/remotes/origin/HEAD`, falling back to
     `main`.
   - With arguments: those files or paths.
   - Only `.go` files. If the scope has none, say so and stop.

2. Spawn the `comment-reviewer` agent with the diff or file list. It is
   read-only and returns a report of findings.

3. Apply the findings.
   - Judge each finding against the code first. If the comment states a
     non-obvious why, leave it open and report it as rejected.
   - Delete or reword comments with the Edit tool, exactly as the report
     says. Do not touch anything else.
   - For a `rename` finding, apply it only when the identifier is local to
     one package and the rename is a few edits. Otherwise leave it open.
   - Skip any finding that would remove a godoc comment, `//go:`
     directive, build tag, license header, or reasoned `//nolint`, and
     tell the user the agent misfired.

4. Run `gofmt -l` and `go vet` on the touched packages (vet also compiles test files).

5. Report: how many findings were applied, and the open ones (renames
   left undone, skipped findings) with `path:line`.

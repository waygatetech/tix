# tix-workflow

A Claude Code plugin that packages the tix ticket workflow. It needs the `tix` CLI on your PATH.

## Install

From a local checkout of this repo, load the plugin from disk:

```
claude --plugin-dir ./plugin
```

`claude plugin install` only installs from a marketplace, and this plugin is not published to one yet.

## Update

Pull the repo and start a new session with the same `--plugin-dir`:

```
git pull
claude --plugin-dir ./plugin
```

## Options

- `ticketModel` (default `sonnet`): the model the `next-ticket` skill runs on. Choices are `sonnet`, `opus`, and `haiku`. Change it with `claude plugin configure tix-workflow`. Option substitution in the skill's `model:` line is unverified in a live session.

## Contents

- `/next-ticket` skill: claims the next tix ticket, writes a scoped plan, implements it in a worktree, and finishes it.
- `/ticket` skill: claims a specific ticket by ID, then runs the `next-ticket` workflow on it.
- `/next-tickets` skill: runs a parallel wave of up to 4 tickets with one combined review gate.
- `/tix-help` skill: a short router from intent (next ticket, a specific ticket, a parallel wave, stuck or reopened work) to the right skill or `tix` command.
- `/tix-reflect` skill: compares one ticket's events, notes, and plan with the `next-ticket` steps and proposes up to five skill edits as diffs. Edits nothing.
- `/no-comments` skill: typed-only. Removes narration, banners, commented-out code, and workaround sermons from Go comments in the diff against the default branch, or in the files you name. Nothing in `next-ticket` runs it.
- `comment-reviewer` agent: a read-only agent that reports Go comments to remove, keeping godoc, `//go:` directives, build tags, license headers, and reasoned `//nolint`. Used by `/no-comments`.
- `scout` agent: a read-only agent that locates the code needed to answer one narrow repository question.
- `test-writer` agent: writes tests that match the repo's conventions and never edits the implementation. It prefers no new test over a bad one, and rejects tests that would pass if every function returned nothing. Used by `next-ticket` step 8.

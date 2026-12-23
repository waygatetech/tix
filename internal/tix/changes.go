package tix

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ticketChanges lists what the ticket changed since commit claimed, in its
// checkout at dir: uncommitted and untracked files, then commits made on the
// checkout's HEAD, the default branch, or the ticket's own branch. Only
// first-parent, non-merge commits count, so work other tickets merged is not
// this ticket's, while this ticket's merged branch still is.
//
// .worktrees/, untracked files under .tix/, the patterns in .tix/check-exempt,
// and the ticket's indexed plan are not changes.
func ticketChanges(ctx context.Context, dir, claimed, prefix string, ticket Ticket) ([]string, error) {
	ignored, err := ignoredChanges(dir, ticket)
	if err != nil {
		return nil, err
	}
	tracked, err := git(ctx, dir, "diff", "--name-only", "--no-renames", "-z", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("listing uncommitted changes: %w", err)
	}
	untracked, err := git(ctx, dir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, fmt.Errorf("listing untracked files: %w", err)
	}
	var changes []string
	for _, file := range strings.Split(tracked, "\x00") {
		if file != "" && !matchAny(ignored, file) {
			changes = append(changes, "uncommitted "+file)
		}
	}
	// Hooks and a repo-local database live in .tix/ and are not ticket work.
	untrackedIgnored := append(slices.Clone(ignored), tixDirName+"/**")
	for _, file := range strings.Split(untracked, "\x00") {
		if file != "" && !matchAny(untrackedIgnored, file) {
			changes = append(changes, "untracked "+file)
		}
	}
	commits, err := ticketCommits(ctx, dir, claimed, prefix, ticket.ID)
	if err != nil {
		return nil, err
	}
	for _, sha := range commits {
		files, err := commitFiles(ctx, dir, sha)
		if err != nil {
			return nil, err
		}
		onlyIgnored := len(files) > 0 && !slices.ContainsFunc(files, func(file string) bool {
			return !matchAny(ignored, file)
		})
		if !onlyIgnored {
			changes = append(changes, "commit "+sha)
		}
	}
	return changes, nil
}

// ignoredChanges is the globs whose files never count as a ticket's change.
// Unlike check, nothing is exempt unless the repo's check-exempt file says so.
func ignoredChanges(dir string, ticket Ticket) ([]string, error) {
	ignored := []string{worktreesDir + "/**"}
	_, err := os.Stat(filepath.Join(dir, tixDirName, "check-exempt"))
	switch {
	case err == nil:
		exempt, err := checkExempt(dir)
		if err != nil {
			return nil, err
		}
		ignored = append(ignored, exempt...)
	case !os.IsNotExist(err):
		return nil, fmt.Errorf("finding check-exempt: %w", err)
	}
	if ticket.Plan != nil && ticket.Plan.Path != "" {
		repo, err := repoPathFor(ticket.Project)
		if err != nil {
			return nil, err
		}
		for _, root := range []string{repo, dir} {
			if rel, err := filepath.Rel(root, ticket.Plan.Path); err == nil {
				ignored = append(ignored, filepath.ToSlash(rel))
			}
		}
	}
	return ignored, nil
}

// ticketCommits lists the commits since claimed that are the ticket's own.
func ticketCommits(ctx context.Context, dir, claimed, prefix, id string) ([]string, error) {
	refs := []string{"HEAD"}
	branch, err := defaultBranch(ctx, dir)
	if err != nil {
		return nil, err
	}
	if branch != "" {
		refs = append(refs, branch)
	}
	legacy, err := legacyNumber(id)
	if err != nil {
		return nil, err
	}
	branches, err := git(ctx, dir, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	if err != nil {
		return nil, fmt.Errorf("listing branches: %w", err)
	}
	for _, name := range strings.Fields(branches) {
		if refMatchesID(name, prefix, id, legacy) {
			refs = append(refs, name)
		}
	}
	var commits []string
	for _, ref := range refs {
		found, err := directCommits(ctx, dir, claimed, ref)
		if err != nil {
			return nil, err
		}
		for _, sha := range found {
			if !slices.Contains(commits, sha) {
				commits = append(commits, sha)
			}
		}
	}
	return commits, nil
}

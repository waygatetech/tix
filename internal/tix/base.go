package tix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// baseEnv names the variable a done hook reads the ticket's base commit from.
const baseEnv = "TIX_BASE_SHA"

// claimEvent is a claim event's data. Base is the project repo's HEAD at claim
// time, empty when the project has no git checkout with a commit.
type claimEvent struct {
	Status string `json:"status"`
	Base   string `json:"base,omitempty"`
}

// projectHead is the HEAD commit of the project's repo. It is "" without error
// when there is none to record: no repo_path, not a git checkout, or no commit.
func projectHead(ctx context.Context, project string) (string, error) {
	repo, err := repoPathFor(project)
	if err != nil {
		return "", fmt.Errorf("finding repo of project %s: %w", project, err)
	}
	if repo == "" || !inGitRepo(repo) {
		return "", nil
	}
	out, err := git(ctx, repo, "rev-parse", "--verify", "-q", "HEAD")
	if exitedOne(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading HEAD of project %s: %w", project, err)
	}
	return strings.TrimSpace(out), nil
}

// inGitRepo reports whether dir or one of its parents holds a .git entry.
func inGitRepo(dir string) bool {
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

// exitedOne reports whether err is a command that ran and exited 1, which is
// how git's quiet queries answer "no".
func exitedOne(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1
}

// ClaimBase is the commit a ticket's gates diff from: the one on its earliest
// claim since it was last done, so reclaiming never drops commits from review.
// It is "" when no claim recorded one.
func ClaimBase(id string) (string, error) {
	events, err := Events(id)
	if err != nil {
		return "", fmt.Errorf("finding base commit of ticket %s: %w", id, err)
	}
	base := ""
	for _, event := range events {
		switch event.Event {
		case "done":
			base = ""
		case "claim":
			if base != "" {
				continue
			}
			var data claimEvent
			if err := json.Unmarshal(event.Data, &data); err != nil {
				return "", fmt.Errorf("decoding claim event of ticket %s: %w", id, err)
			}
			base = data.Base
		}
	}
	return base, nil
}

// defaultBranch is the local default branch of the repo at dir: the one
// origin/HEAD names, else main or master. It is "" when none of those exist.
func defaultBranch(ctx context.Context, dir string) (string, error) {
	var names []string
	out, err := git(ctx, dir, "symbolic-ref", "-q", "--short", "refs/remotes/origin/HEAD")
	switch {
	case err == nil:
		names = append(names, strings.TrimPrefix(strings.TrimSpace(out), "origin/"))
	case !exitedOne(err):
		return "", fmt.Errorf("finding default branch: %w", err)
	}
	for _, name := range append(names, "main", "master") {
		_, err := git(ctx, dir, "show-ref", "-q", "--verify", "refs/heads/"+name)
		if err == nil {
			return name, nil
		}
		if !exitedOne(err) {
			return "", fmt.Errorf("finding default branch: %w", err)
		}
	}
	return "", nil
}

// directCommits lists the non-merge commits made straight on branch since
// commit since: its first-parent history, so merged ticket branches are not
// included.
func directCommits(ctx context.Context, dir, since, branch string) ([]string, error) {
	out, err := git(ctx, dir, "rev-list", "--first-parent", "--no-merges", since+".."+branch)
	if err != nil {
		return nil, fmt.Errorf("listing commits made on %s since claim: %w", branch, err)
	}
	return strings.Fields(out), nil
}

// commitFiles lists the files commit sha changes.
func commitFiles(ctx context.Context, dir, sha string) ([]string, error) {
	out, err := git(ctx, dir, "diff-tree", "-r", "--root", "--no-commit-id", "--name-only", "--no-renames", "-z", sha)
	if err != nil {
		return nil, fmt.Errorf("listing files of commit %s: %w", sha, err)
	}
	return strings.FieldsFunc(out, func(r rune) bool { return r == 0 }), nil
}

// verifyBase fails unless commit sha exists in the checkout at dir and is in
// the history of one of refs.
func verifyBase(ctx context.Context, dir, sha string, refs ...string) error {
	if dir == "" {
		return fmt.Errorf("base commit %s was recorded at claim, but the project has no repo_path", sha)
	}
	if _, err := git(ctx, dir, "cat-file", "-e", sha+"^{commit}"); err != nil {
		return fmt.Errorf("base commit %s recorded at claim is missing; restore it to continue: %w", sha, err)
	}
	for _, ref := range refs {
		_, err := git(ctx, dir, "merge-base", "--is-ancestor", sha, ref)
		if err == nil {
			return nil
		}
		if !exitedOne(err) {
			return fmt.Errorf("checking base commit %s: %w", sha, err)
		}
	}
	return fmt.Errorf("base commit %s recorded at claim is not in the history of %s; "+
		"the branch was rebased or reset, so restore that commit to continue", sha, strings.Join(refs, " or "))
}

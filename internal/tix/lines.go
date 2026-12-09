package tix

import (
	"context"
	"path"
	"strconv"
	"strings"
)

// uncountedFiles are lockfiles whose churn says nothing about how big a change
// was, matched on the file's base name.
var uncountedFiles = map[string]bool{
	"go.sum":            true,
	"package-lock.json": true,
	"yarn.lock":         true,
	"pnpm-lock.yaml":    true,
	"Cargo.lock":        true,
	"poetry.lock":       true,
	"Gemfile.lock":      true,
	"composer.lock":     true,
}

// uncountedSuffixes mark generated code, matched on the file's base name.
var uncountedSuffixes = []string{".pb.go", "_gen.go", ".gen.go", "_generated.go", ".min.js", ".min.css"}

func countsTowardLines(file string) bool {
	base := path.Base(file)
	if uncountedFiles[base] {
		return false
	}
	for _, suffix := range uncountedSuffixes {
		if strings.HasSuffix(base, suffix) {
			return false
		}
	}
	return true
}

// parseNumstat sums added and deleted lines from `git diff --numstat` output
// ("added\tdeleted\tpath" per line), skipping binary rows and files that
// do not count. It reports false when a row is malformed, so a surprise in
// git's output leaves the size unknown rather than wrong.
func parseNumstat(out string) (int, bool) {
	total := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 {
			return 0, false
		}
		if fields[0] == "-" && fields[1] == "-" {
			continue
		}
		added, err := strconv.Atoi(fields[0])
		if err != nil {
			return 0, false
		}
		deleted, err := strconv.Atoi(fields[1])
		if err != nil {
			return 0, false
		}
		if countsTowardLines(fields[2]) {
			total += added + deleted
		}
	}
	return total, true
}

// doneLines is the measured size of a ticket being closed from dir with HEAD
// state commit. It is nil unless dir is a different checkout from mainRepo (a
// worktree) with nothing uncommitted, measured against mainRepo's HEAD.
func doneLines(ctx context.Context, mainRepo, dir string, commit *doneCommit) *int {
	if commit == nil || commit.Dirty || mainRepo == "" || dir == mainRepo {
		return nil
	}
	base, err := git(ctx, mainRepo, "rev-parse", "HEAD")
	if err != nil {
		return nil
	}
	return changedLines(ctx, dir, strings.TrimSpace(base))
}

// changedLines is the lines the commits in dir add or delete since its merge
// base with base, tests included. It is nil whenever git cannot say, since a
// guessed size would poison calibration.
func changedLines(ctx context.Context, dir, base string) *int {
	mergeBase, err := git(ctx, dir, "merge-base", "HEAD", base)
	if err != nil {
		return nil
	}
	out, err := git(ctx, dir, "diff", "--numstat", "--no-renames", strings.TrimSpace(mergeBase), "HEAD")
	if err != nil {
		return nil
	}
	total, ok := parseNumstat(out)
	if !ok {
		return nil
	}
	return &total
}

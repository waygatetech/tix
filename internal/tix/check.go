package tix

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"go/format"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// conceptsFile is the repo's concepts registry. Its edits are judged against
// the plan's new_concepts rather than its paths.
const conceptsFile = "concepts.yaml"

// defaultCheckExempt are toolchain-managed files a plan never has to declare.
// A repo replaces the list with .tix/check-exempt, one glob per line.
var defaultCheckExempt = []string{"go.mod", "go.sum"}

// CheckResult is how a ticket's diff strays from its plan. Empty means it
// conforms.
type CheckResult struct {
	OutOfScope         []string `json:"out_of_scope"`
	UndeclaredConcepts []string `json:"undeclared_concepts"`
}

// OK reports whether the diff conforms to the plan.
func (r CheckResult) OK() bool {
	return len(r.OutOfScope) == 0 && len(r.UndeclaredConcepts) == 0
}

// Check compares the files changed since the merge base with base, or since the
// commit recorded at claim when that is older, (committed, uncommitted, and
// untracked) to the ticket's indexed plan. It fails when the plan changed on
// disk since it was indexed, or the recorded commit is missing or rebased away.
func Check(ctx context.Context, id string, base string) (CheckResult, error) {
	ticket, err := Show(id)
	if err != nil {
		return CheckResult{}, err
	}
	plan, err := verifyPlan(ctx, id)
	if err != nil {
		return CheckResult{}, err
	}
	if plan == nil {
		return CheckResult{}, fmt.Errorf("ticket %s has no indexed plan; run tix plan first", id)
	}
	repo, err := repoPathFor(ticket.Project)
	if err != nil {
		return CheckResult{}, err
	}
	if repo == "" {
		return CheckResult{}, fmt.Errorf("project %q has no repo_path", ticket.Project)
	}
	prefix, err := PrefixFor(ticket.Project)
	if err != nil {
		return CheckResult{}, err
	}
	legacy, err := legacyNumber(id)
	if err != nil {
		return CheckResult{}, err
	}
	dir := ticketDir(ctx, repo, prefix, id, legacy)

	mergeBase, err := git(ctx, dir, "merge-base", "HEAD", base)
	if err != nil {
		return CheckResult{}, err
	}
	mergeBase = strings.TrimSpace(mergeBase)
	claimed, err := ClaimBase(id)
	if err != nil {
		return CheckResult{}, err
	}
	var direct []string // commits made straight on base since claim
	if claimed != "" {
		if err := verifyBase(ctx, dir, claimed, "HEAD", base); err != nil {
			return CheckResult{}, err
		}
		// The older of the two, so commits made on base since claim count.
		older, err := git(ctx, dir, "merge-base", mergeBase, claimed)
		if err != nil {
			return CheckResult{}, fmt.Errorf("finding diff base: %w", err)
		}
		mergeBase = strings.TrimSpace(older)
		// A worktree cut before them does not hold these commits.
		if direct, err = directCommits(ctx, dir, claimed, base); err != nil {
			return CheckResult{}, err
		}
	}
	diffed, err := git(ctx, dir, "diff", "--name-only", "--no-renames", "-z", mergeBase)
	if err != nil {
		return CheckResult{}, err
	}
	untracked, err := git(ctx, dir, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return CheckResult{}, err
	}

	exempt, err := checkExempt(dir)
	if err != nil {
		return CheckResult{}, err
	}
	exempt = append(exempt, conceptsFile)
	// The plan may have been indexed from either checkout.
	for _, root := range []string{repo, dir} {
		if rel, err := filepath.Rel(root, plan.Path); err == nil && plan.Path != "" {
			exempt = append(exempt, filepath.ToSlash(rel))
		}
	}

	var result CheckResult
	seen := map[string]bool{}
	for _, file := range strings.Split(diffed+untracked, "\x00") {
		if file == "" || seen[file] {
			continue
		}
		seen[file] = true
		if matchAny(exempt, file) || matchAny(plan.Paths, file) {
			continue
		}
		if strings.HasSuffix(file, ".go") && gofmtOnly(ctx, dir, mergeBase, file) {
			continue
		}
		result.OutOfScope = append(result.OutOfScope, file)
	}
	var conceptCommits []string
	for _, sha := range direct {
		files, err := commitFiles(ctx, dir, sha)
		if err != nil {
			return CheckResult{}, err
		}
		for _, file := range files {
			if file == conceptsFile {
				conceptCommits = append(conceptCommits, sha)
			}
			// Files in the diff above are already judged.
			if seen[file] || matchAny(exempt, file) || matchAny(plan.Paths, file) || slices.Contains(result.OutOfScope, file) {
				continue
			}
			result.OutOfScope = append(result.OutOfScope, file)
		}
	}
	sort.Strings(result.OutOfScope)

	if seen[conceptsFile] {
		// A missing file at the merge base just means every concept is new.
		before, _ := git(ctx, dir, "show", mergeBase+":"+conceptsFile)
		after, err := os.ReadFile(filepath.Join(dir, conceptsFile))
		if err != nil && !os.IsNotExist(err) {
			return CheckResult{}, fmt.Errorf("reading %s: %w", conceptsFile, err)
		}
		if result.UndeclaredConcepts, err = undeclaredConcepts([]byte(before), after, plan.NewConcepts); err != nil {
			return CheckResult{}, err
		}
	}
	for _, sha := range conceptCommits {
		// As above, a version that cannot be shown is an empty registry.
		before, _ := git(ctx, dir, "show", sha+"^:"+conceptsFile)
		after, _ := git(ctx, dir, "show", sha+":"+conceptsFile)
		added, err := undeclaredConcepts([]byte(before), []byte(after), plan.NewConcepts)
		if err != nil {
			return CheckResult{}, err
		}
		for _, concept := range added {
			if !slices.Contains(result.UndeclaredConcepts, concept) {
				result.UndeclaredConcepts = append(result.UndeclaredConcepts, concept)
			}
		}
	}
	return result, nil
}

// gofmtOnly reports whether file differs from its merge-base version only by
// formatting: both versions format to the same source and the current one is
// already gofmt-clean. A file that is new, deleted, or does not parse is not.
func gofmtOnly(ctx context.Context, dir, mergeBase, file string) bool {
	before, err := git(ctx, dir, "show", mergeBase+":"+file)
	if err != nil {
		return false
	}
	after, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return false
	}
	formattedBefore, err := format.Source([]byte(before))
	if err != nil {
		return false
	}
	formattedAfter, err := format.Source(after)
	if err != nil {
		return false
	}
	return bytes.Equal(formattedBefore, formattedAfter) && bytes.Equal(after, formattedAfter)
}

// worktreesDir holds a repo's per-ticket git worktrees, each named for its
// ticket's <key>-<id>.
const worktreesDir = ".worktrees"

// ticketDir is where a ticket's work lives: <repo>/.worktrees/<prefix>-<hex>,
// or <prefix>-<legacy> for a ticket numbered before UUIDs, when git lists it
// as a worktree of repo, else repo. Any hex prefix of id counts, since the
// worktree may predate its short id growing. Anything git cannot answer, such
// as a repo that is not a git checkout, falls back to repo.
func ticketDir(ctx context.Context, repo, prefix, id string, legacy int) string {
	if repo == "" {
		return repo
	}
	candidates, err := filepath.Glob(filepath.Join(repo, worktreesDir, prefix+"-*"))
	if err != nil {
		return repo
	}
	for _, candidate := range candidates {
		if refMatchesID(filepath.Base(candidate), prefix, id, legacy) && isWorktree(ctx, repo, candidate) {
			return candidate
		}
	}
	return repo
}

// isWorktree reports whether git lists dir as a worktree of repo, the main
// checkout included.
func isWorktree(ctx context.Context, repo, dir string) bool {
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	list, err := git(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(list, "\n") {
		path, ok := strings.CutPrefix(line, "worktree ")
		if !ok {
			continue
		}
		if got, err := filepath.EvalSymlinks(path); err == nil && got == want {
			return true
		}
	}
	return false
}

// linkedWorktree is the root of the checkout holding dir when it is a linked
// worktree of repo, else "". The main checkout is not linked, so callers there
// keep falling back to ticketDir.
func linkedWorktree(ctx context.Context, repo, dir string) string {
	if repo == "" || dir == "" {
		return ""
	}
	top, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return ""
	}
	top = strings.TrimSpace(top)
	gotTop, err := filepath.EvalSymlinks(top)
	if err != nil {
		return ""
	}
	if gotRepo, err := filepath.EvalSymlinks(repo); err != nil || gotRepo == gotTop {
		return ""
	}
	if !isWorktree(ctx, repo, top) {
		return ""
	}
	return top
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s in %s: %w: %s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

func checkExempt(repo string) ([]string, error) {
	f, err := os.Open(filepath.Join(repo, tixDirName, "check-exempt"))
	if os.IsNotExist(err) {
		return append([]string(nil), defaultCheckExempt...), nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading check-exempt: %w", err)
	}
	defer f.Close()
	var globs []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" && !strings.HasPrefix(line, "#") {
			globs = append(globs, line)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading check-exempt: %w", err)
	}
	return globs, nil
}

func matchAny(globs []string, file string) bool {
	for _, glob := range globs {
		if matchGlob(strings.Split(glob, "/"), strings.Split(file, "/")) {
			return true
		}
	}
	return false
}

// matchGlob matches slash-separated segments with path.Match, plus "**" for
// any number of whole segments.
func matchGlob(glob, file []string) bool {
	if len(glob) == 0 {
		return len(file) == 0
	}
	if glob[0] == "**" {
		for i := 0; i <= len(file); i++ {
			if matchGlob(glob[1:], file[i:]) {
				return true
			}
		}
		return false
	}
	if len(file) == 0 {
		return false
	}
	ok, err := path.Match(glob[0], file[0])
	return err == nil && ok && matchGlob(glob[1:], file[1:])
}

// undeclaredConcepts lists concepts the registry gained that the plan did not
// declare as new.
func undeclaredConcepts(before, after []byte, declared []string) ([]string, error) {
	old, err := conceptNames(before)
	if err != nil {
		return nil, fmt.Errorf("parsing %s at merge base: %w", conceptsFile, err)
	}
	cur, err := conceptNames(after)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", conceptsFile, err)
	}
	allowed := map[string]bool{}
	for _, c := range declared {
		allowed[c] = true
	}
	var undeclared []string
	for c := range cur {
		if !old[c] && !allowed[c] {
			undeclared = append(undeclared, c)
		}
	}
	sort.Strings(undeclared)
	return undeclared, nil
}

// conceptNames is the set of names a registry defines.
func conceptNames(data []byte) (map[string]bool, error) {
	concepts, err := parseConcepts(data)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, c := range concepts {
		names[c.Name] = true
	}
	return names, nil
}

// parseConcepts reads a registry that is a map keyed by concept, or a list of
// names or of entries with a name field, optionally under a top-level
// "concepts" key. Entries keep their file order.
func parseConcepts(data []byte) ([]Concept, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	node := doc.Content[0]
	if node.Kind == yaml.MappingNode && len(node.Content) == 2 && node.Content[0].Value == "concepts" {
		node = node.Content[1]
	}
	var concepts []Concept
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i < len(node.Content); i += 2 {
			var c Concept
			if value := node.Content[i+1]; value.Kind == yaml.MappingNode {
				if err := value.Decode(&c); err != nil {
					return nil, fmt.Errorf("line %d: %w", value.Line, err)
				}
			}
			c.Name = node.Content[i].Value
			concepts = append(concepts, c)
		}
	case yaml.SequenceNode:
		for _, item := range node.Content {
			if item.Kind == yaml.ScalarNode {
				concepts = append(concepts, Concept{Name: item.Value})
				continue
			}
			var c Concept
			if err := item.Decode(&c); err != nil || c.Name == "" {
				return nil, fmt.Errorf("line %d: concept entry has no name", item.Line)
			}
			concepts = append(concepts, c)
		}
	}
	return concepts, nil
}

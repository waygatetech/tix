package tix

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// doneOutputCap bounds how much hook stdout a done_attempt event keeps.
const doneOutputCap = 64 << 10

// doneAttempt is a done_attempt event's data. Output is the hook's stdout,
// kept as JSON when it parses and as a string otherwise; tix reads nothing
// from it but an optional top-level "stage".
type doneAttempt struct {
	Result string `json:"result"`
	Stage  string `json:"stage,omitempty"`
	Output any    `json:"output,omitempty"`
}

// doneCommit is a done event's data: where the repo stood when the ticket
// closed. Dirty means the change was not committed yet, so audit attributes the
// ticket to the commit made on top of SHA.
type doneCommit struct {
	SHA    string `json:"sha"`
	Branch string `json:"branch"`
	Dirty  bool   `json:"dirty"`
}

// headCommit is nil when repo is not a git checkout with a commit: recording
// where a ticket landed is best effort and never blocks done.
func headCommit(ctx context.Context, repo string) *doneCommit {
	if repo == "" {
		return nil
	}
	sha, err := git(ctx, repo, "rev-parse", "HEAD")
	if err != nil {
		return nil
	}
	branch, err := git(ctx, repo, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return nil
	}
	status, err := git(ctx, repo, "status", "--porcelain")
	if err != nil {
		return nil
	}
	return &doneCommit{
		SHA:    strings.TrimSpace(sha),
		Branch: strings.TrimSpace(branch),
		Dirty:  strings.TrimSpace(status) != "",
	}
}

// RunDone runs the project's done hook (.tix/done-hook in its repo, else
// ~/.tix/done-hook) with the ticket ID as its argument. It runs from cwd when
// cwd is inside a linked worktree of the project's repo, else from the ticket's
// .worktrees/<ref> worktree when it has one, else the repo directory. Pass ""
// for cwd when the caller's directory says nothing about the ticket. A failing
// hook records a failed done_attempt and leaves the ticket open; a passing one,
// or no hook, records a pass and closes it, with that checkout's HEAD on the
// done event. With or without a hook, a plan that is awaiting review or has
// changed on disk leaves the ticket open, as does a base commit from claim that
// is missing or rebased away. The hook gets that commit in TIX_BASE_SHA. A
// ticket with no plan stays open if it changed anything since claim, and in a
// gates-required project so does every ticket while a hook is missing.
func RunDone(ctx context.Context, id string, cwd string) error {
	ticket, err := Show(id)
	if err != nil {
		return err
	}
	if err := requireReviewedPlan(ctx, id); err != nil {
		return err
	}
	hook, err := hookPath(ticket.Project, "done-hook")
	if err != nil {
		return err
	}
	// mainRepo is the checkout the ticket's work merges into; actual lines are
	// measured against its HEAD, and only for a ticket worked in a worktree.
	mainRepo, repo, prefix, err := ticketCheckout(ctx, ticket, cwd)
	if err != nil {
		return err
	}
	claimed, err := verifiedClaimBase(ctx, id, repo)
	if err != nil {
		return err
	}
	if err := requireHooks(ticket, prefix); err != nil {
		return err
	}
	if err := requirePlanForChanges(ctx, ticket, mainRepo, repo, claimed, prefix); err != nil {
		return err
	}
	attempt := doneAttempt{Result: "pass"}
	if hook == "" {
		commit := headCommit(ctx, repo)
		return closeTicket(id, &attempt, commit, doneLines(ctx, mainRepo, repo, commit))
	}
	cmd := exec.CommandContext(ctx, hook, id)
	cmd.Dir = repo
	// Set even when empty, so an inherited value never reaches the hook.
	cmd.Env = append(os.Environ(), baseEnv+"="+claimed)
	cmd.Stderr = os.Stderr
	out, runErr := cmd.Output()
	if len(out) > doneOutputCap {
		out = out[:doneOutputCap]
	}
	attempt.Output = hookOutput(out)
	if runErr == nil {
		// The hook can run for minutes, long enough for the plan to change.
		if err := requireReviewedPlan(ctx, id); err != nil {
			return err
		}
		if err := requirePlanForChanges(ctx, ticket, mainRepo, repo, claimed, prefix); err != nil {
			return err
		}
		commit := headCommit(ctx, repo)
		return closeTicket(id, &attempt, commit, doneLines(ctx, mainRepo, repo, commit))
	}
	attempt.Result = "fail"
	attempt.Stage = failedStage(hook, out)
	if err := recordEvent(db, id, "done_attempt", attempt); err != nil {
		return err
	}
	return fmt.Errorf("done hook %s failed at %s: %w\n%s", hook, attempt.Stage, runErr, out)
}

// CloseNoChange closes a ticket that changed nothing since claim, without
// running hooks. It refuses when that cannot be verified. cwd is as in RunDone.
func CloseNoChange(ctx context.Context, id string, cwd string) error {
	ticket, err := Show(id)
	if err != nil {
		return err
	}
	mainRepo, repo, prefix, err := ticketCheckout(ctx, ticket, cwd)
	if err != nil {
		return err
	}
	ref, err := shortRef(prefix, id)
	if err != nil {
		return err
	}
	if ticket.Status == "done" {
		return fmt.Errorf("ticket %s is already done; see tix show %s", ref, ref)
	}
	if repo == "" || !inGitRepo(repo) {
		return fmt.Errorf("project %q has no git checkout to verify; run tix done %s", ticket.Project, ref)
	}
	claimed, err := verifiedClaimBase(ctx, id, repo)
	if err != nil {
		return err
	}
	// As with done, a plan awaiting review or changed on disk holds the ticket.
	if err := requireReviewedPlan(ctx, id); err != nil {
		return err
	}
	if claimed == "" {
		return fmt.Errorf("ticket %s has no commit recorded at claim, so no change cannot be verified; "+
			"run tix plan %s --file plans/%s.md, then tix done %s", ref, ref, ref, ref)
	}
	changes, err := checkoutChanges(ctx, mainRepo, repo, claimed, prefix, ticket)
	if err != nil {
		return fmt.Errorf("finding changes of ticket %s: %w", ref, err)
	}
	if len(changes) > 0 {
		return fmt.Errorf("ticket %s changed since claim:\n  %s\nrun tix plan %s --file plans/%s.md, then tix done %s",
			ref, strings.Join(changes, "\n  "), ref, ref, ref)
	}
	// No commit on the done event: none is this ticket's for audit to watch.
	return closeTicket(id, nil, nil, nil)
}

// ticketCheckout finds the project's main checkout and the one holding the
// ticket's work: cwd's linked worktree, else the ticket's, else the main one.
func ticketCheckout(ctx context.Context, ticket Ticket, cwd string) (mainRepo, repo, prefix string, err error) {
	mainRepo, err = repoPathFor(ticket.Project)
	if err != nil {
		return "", "", "", err
	}
	prefix, err = PrefixFor(ticket.Project)
	if err != nil {
		return "", "", "", err
	}
	if wt := linkedWorktree(ctx, mainRepo, cwd); wt != "" {
		return mainRepo, wt, prefix, nil
	}
	legacy, err := legacyNumber(ticket.ID)
	if err != nil {
		return "", "", "", err
	}
	return mainRepo, ticketDir(ctx, mainRepo, prefix, ticket.ID, legacy), prefix, nil
}

// verifiedClaimBase is ClaimBase, failing when the commit is missing from the
// checkout at dir or has been rebased away.
func verifiedClaimBase(ctx context.Context, id, dir string) (string, error) {
	claimed, err := ClaimBase(id)
	if err != nil || claimed == "" {
		return "", err
	}
	refs := []string{"HEAD"}
	if dir != "" {
		branch, err := defaultBranch(ctx, dir)
		if err != nil {
			return "", err
		}
		if branch != "" {
			refs = append(refs, branch)
		}
	}
	if err := verifyBase(ctx, dir, claimed, refs...); err != nil {
		return "", err
	}
	return claimed, nil
}

// requireHooks fails a gates-required project that lacks a plan or done hook.
func requireHooks(ticket Ticket, prefix string) error {
	required, err := gatesRequired(ticket.Project)
	if err != nil || !required {
		return err
	}
	for _, name := range []string{"plan-hook", "done-hook"} {
		hook, err := hookPath(ticket.Project, name)
		if err != nil {
			return err
		}
		if hook == "" {
			ref, err := shortRef(prefix, ticket.ID)
			if err != nil {
				return err
			}
			return fmt.Errorf("project %q requires gates but has no %s; add .tix/%s to its repo or ~/.tix/%s, then run tix done %s",
				ticket.Project, name, name, name, ref)
		}
	}
	return nil
}

// requirePlanForChanges fails a ticket with no indexed plan that changed
// anything since claim, or whose changes cannot be told for want of a claim
// commit. A ticket already done, or outside git, passes.
func requirePlanForChanges(ctx context.Context, ticket Ticket, mainRepo, dir, claimed, prefix string) error {
	if ticket.Plan != nil || ticket.Status == "done" || dir == "" || !inGitRepo(dir) {
		return nil
	}
	ref, err := shortRef(prefix, ticket.ID)
	if err != nil {
		return err
	}
	next := fmt.Sprintf("run tix plan %s --file plans/%s.md, then tix done %s", ref, ref, ref)
	if claimed == "" {
		return fmt.Errorf("ticket %s has no indexed plan and no commit recorded at claim; %s", ref, next)
	}
	changes, err := checkoutChanges(ctx, mainRepo, dir, claimed, prefix, ticket)
	if err != nil {
		return fmt.Errorf("finding changes of ticket %s: %w", ref, err)
	}
	if len(changes) > 0 {
		return fmt.Errorf("ticket %s has no indexed plan but changed since claim:\n  %s\n%s",
			ref, strings.Join(changes, "\n  "), next)
	}
	return nil
}

// shortRef is the <key>-<id> tix show prints, which names plans and branches.
func shortRef(prefix, id string) (string, error) {
	shorts, err := ShortIDMap()
	if err != nil {
		return "", fmt.Errorf("shortening ticket ID %s: %w", id, err)
	}
	return FormatID(prefix, id, shorts), nil
}

// requireReviewedPlan fails when the ticket's plan changed on disk or still
// awaits review. A ticket without a plan passes.
func requireReviewedPlan(ctx context.Context, id string) error {
	plan, err := verifyPlan(ctx, id)
	if err != nil {
		return err
	}
	if plan != nil && plan.Review != nil && plan.Review.State == ReviewAwaiting {
		return fmt.Errorf("%w: run tix approve after a human rules", ErrAwaitingReview)
	}
	return nil
}

// hookOutput keeps JSON stdout as JSON so tix stats can query it, and anything
// else as a string. Empty output is omitted.
func hookOutput(out []byte) any {
	if len(bytes.TrimSpace(out)) == 0 {
		return nil
	}
	if json.Valid(out) {
		return json.RawMessage(out)
	}
	return string(out)
}

// failedStage is the hook's own "stage" when its stdout is a JSON object
// naming one, else the hook's file name.
func failedStage(hook string, out []byte) string {
	var result struct {
		Stage string `json:"stage"`
	}
	if json.Unmarshal(out, &result) == nil && result.Stage != "" {
		return result.Stage
	}
	return filepath.Base(hook)
}

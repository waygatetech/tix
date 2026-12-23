package tix

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunDoneRecordsAttempts(t *testing.T) {
	tests := []struct {
		name       string
		hook       string // script body; "" means no hook
		wantStatus string
		wantData   string // last done_attempt's data
	}{
		{"no hook passes", "", "done", `{"result":"pass"}`},
		{"passing hook keeps JSON output", `echo '{"findings":2}'`, "done", `{"result":"pass","output":{"findings":2}}`},
		{"failing hook names its stage", `echo '{"stage":"test","findings":1}'; exit 1`, "in_progress", `{"result":"fail","stage":"test","output":{"stage":"test","findings":1}}`},
		{"plain output falls back to hook name", `echo 'vet: bad'; exit 2`, "in_progress", `{"result":"fail","stage":"done-hook","output":"vet: bad\n"}`},
		{"hook runs in the repo with the ticket ID", `[ -d .tix ] && [ "$1" = "$TICKET" ]`, "done", `{"result":"pass"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupTestDB(t)
			t.Setenv("HOME", t.TempDir())
			repo := t.TempDir()
			if _, err := CreateProject(Project{Name: "acme", Key: "ac", RepoPath: repo}); err != nil {
				t.Fatalf("CreateProject: %v", err)
			}
			id64, err := Add("ship it", "", 1, "acme", nil)
			if err != nil {
				t.Fatalf("Add: %v", err)
			}
			id := id64
			if _, err := ClaimNext("acme"); err != nil {
				t.Fatalf("ClaimNext: %v", err)
			}
			t.Setenv("TICKET", id)
			if tt.hook != "" {
				if err := os.MkdirAll(filepath.Join(repo, ".tix"), 0o755); err != nil {
					t.Fatal(err)
				}
				script := "#!/bin/sh\n" + tt.hook + "\n"
				if err := os.WriteFile(filepath.Join(repo, ".tix", "done-hook"), []byte(script), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			err = RunDone(context.Background(), id, "")
			if (err != nil) != (tt.wantStatus != "done") {
				t.Fatalf("RunDone err = %v, want error only when the ticket stays open", err)
			}
			ticket, err := Show(id)
			if err != nil {
				t.Fatalf("Show: %v", err)
			}
			if ticket.Status != tt.wantStatus {
				t.Fatalf("status = %q, want %q", ticket.Status, tt.wantStatus)
			}
			events, err := Events(id)
			if err != nil {
				t.Fatalf("Events: %v", err)
			}
			var got string
			for _, e := range events {
				if e.Event == "done_attempt" {
					got = string(e.Data)
				}
			}
			if !jsonEqual(t, got, tt.wantData) {
				t.Fatalf("done_attempt data = %s, want %s", got, tt.wantData)
			}
		})
	}
}

func TestHookOutputKeepsTruncatedJSONAsString(t *testing.T) {
	cut := `{"findings":` + strings.Repeat("1", doneOutputCap)
	if got := hookOutput([]byte(cut[:doneOutputCap])); got != cut[:doneOutputCap] {
		t.Fatalf("hookOutput kept %T, want the string", got)
	}
	if got := hookOutput([]byte("  \n")); got != nil {
		t.Fatalf("hookOutput(blank) = %v, want nil", got)
	}
}

func jsonEqual(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal([]byte(a), &x); err != nil {
		t.Fatalf("parsing %q: %v", a, err)
	}
	if err := json.Unmarshal([]byte(b), &y); err != nil {
		t.Fatalf("parsing %q: %v", b, err)
	}
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	return string(xb) == string(yb)
}

func TestRunDoneInWorktree(t *testing.T) {
	setupTestDB(t)
	t.Setenv("HOME", t.TempDir())
	if _, err := CreateProject(Project{Name: "acme", Key: "ac"}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	id64, err := Add("ship it", "", 1, "acme", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	id := id64
	ref := FormatID("ac", id, nil)
	repo, _ := gitRepo(t, ref)
	if _, err := db.Exec(`UPDATE projects SET repo_path = ? WHERE name = 'acme'`, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := ClaimNext("acme"); err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	// The hook lives in the main checkout but must run in the worktree.
	if err := os.MkdirAll(filepath.Join(repo, ".tix"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n[ \"$(git rev-parse --abbrev-ref HEAD)\" = \"" + ref + "\" ]\n"
	if err := os.WriteFile(filepath.Join(repo, ".tix", "done-hook"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := RunDone(context.Background(), id, ""); err != nil {
		t.Fatalf("RunDone: %v", err)
	}
	events, err := Events(id)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	var done doneCommit
	for _, e := range events {
		if e.Event == "done" {
			if err := json.Unmarshal(e.Data, &done); err != nil {
				t.Fatalf("done data: %v", err)
			}
		}
	}
	if done.Branch != ref {
		t.Fatalf("done event branch = %q, want %q", done.Branch, ref)
	}
}

func TestRunDoneFromCwdWorktree(t *testing.T) {
	setupTestDB(t)
	t.Setenv("HOME", t.TempDir())
	if _, err := CreateProject(Project{Name: "acme", Key: "ac"}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	repo, run := gitRepo(t)
	if _, err := db.Exec(`UPDATE projects SET repo_path = ? WHERE name = 'acme'`, repo); err != nil {
		t.Fatal(err)
	}
	// A worktree outside .worktrees/<ref>, as Claude Code or a person makes them.
	other := filepath.Join(t.TempDir(), "elsewhere")
	run(repo, "worktree", "add", "-q", other, "-b", "elsewhere")
	sub := filepath.Join(other, "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		cwd  string
		// ticketBranch means the ticket's own .worktrees/<ref> branch.
		want string
	}{
		{"linked worktree subdir wins", sub, "elsewhere"},
		{"main checkout falls back to the ticket worktree", repo, "ticketBranch"},
		{"unrelated dir falls back to the ticket worktree", t.TempDir(), "ticketBranch"},
		{"no cwd falls back to the ticket worktree", "", "ticketBranch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id64, err := Add(tt.name, "", 1, "acme", nil)
			if err != nil {
				t.Fatalf("Add: %v", err)
			}
			id := id64
			ref := FormatID("ac", id, nil)
			run(repo, "worktree", "add", "-q", filepath.Join(worktreesDir, ref), "-b", ref)
			planTicket(t, id, repo, "ac")
			want := tt.want
			if want == "ticketBranch" {
				want = ref
			}

			if err := RunDone(context.Background(), id, tt.cwd); err != nil {
				t.Fatalf("RunDone: %v", err)
			}
			events, err := Events(id)
			if err != nil {
				t.Fatalf("Events: %v", err)
			}
			var done doneCommit
			for _, e := range events {
				if e.Event == "done" {
					if err := json.Unmarshal(e.Data, &done); err != nil {
						t.Fatalf("done data: %v", err)
					}
				}
			}
			if done.Branch != want {
				t.Fatalf("done event branch = %q, want %q", done.Branch, want)
			}
		})
	}
}

// writeHook installs an executable hook script in repo's .tix directory.
func writeHook(t *testing.T, repo, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, ".tix", name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func requireOpen(t *testing.T, id string) {
	t.Helper()
	ticket, err := Show(id)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if ticket.Status == "done" {
		t.Fatal("ticket closed, want it left open")
	}
}

func TestUnapprovedPlanCannotClose(t *testing.T) {
	edit := func(t *testing.T, id, path, content string) {
		if err := os.WriteFile(path, []byte(content+"more\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name     string
		doneHook bool
		change   func(t *testing.T, id, path, content string)
		check    bool // Check must fail too
	}{
		{"edited plan, no done hook", false, edit, true},
		{"edited plan, passing done hook", true, edit, true},
		{"edited ticket body", false, func(t *testing.T, id, _, _ string) {
			if _, err := db.Exec(`UPDATE tickets SET body = 'other' WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"approval without a hash", false, func(t *testing.T, id, _, _ string) {
			if _, err := db.Exec(`UPDATE tickets SET plan = json_remove(plan, '$.review.hash') WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"awaiting review and unchanged, no done hook", false, func(t *testing.T, id, _, _ string) {
			if _, err := db.Exec(`UPDATE tickets SET plan = json_set(plan, '$.review.state', ?) WHERE id = ?`, ReviewAwaiting, id); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"awaiting review and unchanged, passing done hook", true, func(t *testing.T, id, _, _ string) {
			if _, err := db.Exec(`UPDATE tickets SET plan = json_set(plan, '$.review.state', ?) WHERE id = ?`, ReviewAwaiting, id); err != nil {
				t.Fatal(err)
			}
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, _, path, content := approvedPlan(t)
			if tt.doneHook {
				writeHook(t, filepath.Dir(filepath.Dir(path)), "done-hook", "exit 0")
			}
			tt.change(t, id, path, content)

			if tt.check {
				if _, err := Check(context.Background(), id, "main"); !errors.Is(err, ErrAwaitingReview) {
					t.Fatalf("Check err = %v, want ErrAwaitingReview", err)
				}
			}
			if err := RunDone(context.Background(), id, ""); !errors.Is(err, ErrAwaitingReview) {
				t.Fatalf("RunDone err = %v, want ErrAwaitingReview", err)
			}
			if got := reviewState(t, id); got != ReviewAwaiting {
				t.Errorf("state = %q, want %q", got, ReviewAwaiting)
			}
			requireOpen(t, id)
		})
	}
}

func TestPlanEditedDuringDoneHook(t *testing.T) {
	id, _, path, _ := approvedPlan(t)
	writeHook(t, filepath.Dir(filepath.Dir(path)), "done-hook", "echo more >> '"+path+"'")

	if err := RunDone(context.Background(), id, ""); !errors.Is(err, ErrAwaitingReview) {
		t.Fatalf("RunDone err = %v, want ErrAwaitingReview", err)
	}
	requireOpen(t, id)
}

func TestMissingPlanFileFails(t *testing.T) {
	id, _, path, _ := approvedPlan(t)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := Check(context.Background(), id, "main"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Check err = %v, want a missing file", err)
	}
	if err := RunDone(context.Background(), id, ""); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("RunDone err = %v, want a missing file", err)
	}
	requireOpen(t, id)
}

func TestRunDoneRetiersChangedTierZeroPlan(t *testing.T) {
	tests := []struct {
		name     string
		hook     string // plan hook at done time; "" removes it
		wantDone bool
		wantWait bool // the error is ErrAwaitingReview
	}{
		{"still tier 0 closes", `echo '{"tier":0}'`, true, false},
		{"raised to tier 1 waits", `echo '{"tier":1}'`, false, true},
		{"failing hook stays open", `exit 1`, false, false},
		{"missing hook stays open", "", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, _, path, content := approvedPlan(t)
			repo := filepath.Dir(filepath.Dir(path))
			writeHook(t, repo, "plan-hook", `echo '{"tier":0}'`)
			if _, err := IndexPlan(context.Background(), id, path); err != nil {
				t.Fatalf("IndexPlan: %v", err)
			}
			if err := os.WriteFile(path, []byte(content+"more\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if tt.hook == "" {
				if err := os.Remove(filepath.Join(repo, ".tix", "plan-hook")); err != nil {
					t.Fatal(err)
				}
			} else {
				writeHook(t, repo, "plan-hook", tt.hook)
			}

			err := RunDone(context.Background(), id, "")
			if (err == nil) != tt.wantDone || errors.Is(err, ErrAwaitingReview) != tt.wantWait {
				t.Fatalf("RunDone err = %v, want done %v, awaiting %v", err, tt.wantDone, tt.wantWait)
			}
			if !tt.wantDone {
				requireOpen(t, id)
			}
		})
	}
}

func TestClosingFromElsewhereSeesOwnWorktree(t *testing.T) {
	tests := []struct {
		name  string
		close func(context.Context, string, string) error
		from  string // worktree the ticket is closed from
	}{
		{"done from another ticket's worktree", RunDone, filepath.Join(worktreesDir, "ap-0000")},
		{"close from another ticket's worktree", CloseNoChange, filepath.Join(worktreesDir, "ap-0000")},
		{"close from an unrelated worktree", CloseNoChange, "elsewhere"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, ref, repo, run := changeRepo(t)
			own := addWorktree(run, repo, ref)
			writeFile(t, filepath.Join(own, "mine.txt"), "uncommitted\n")
			from := filepath.Join(repo, tt.from)
			run(repo, "worktree", "add", "-q", from, "-b", "other")

			err := tt.close(context.Background(), id, from)
			if err == nil || !strings.Contains(err.Error(), "mine.txt") {
				t.Fatalf("err = %v, want it to list mine.txt", err)
			}
		})
	}
}

func TestOwnWorkStillCounts(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, ref, repo string, run gitRun)
	}{
		{"own branch already merged", func(t *testing.T, ref, repo string, run gitRun) {
			run(repo, "checkout", "-q", "-b", ref)
			commitFile(t, run, repo, "mine.txt")
			run(repo, "checkout", "-q", "main")
			run(repo, "merge", "-q", "--no-ff", "-m", "merge mine", ref)
		}},
		{"empty commit", func(_ *testing.T, _, repo string, run gitRun) {
			run(repo, "commit", "-q", "--allow-empty", "-m", "empty")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, ref, repo, run := changeRepo(t)
			tt.change(t, ref, repo, run)

			err := CloseNoChange(context.Background(), id, "")
			if err == nil || !strings.Contains(err.Error(), "commit ") {
				t.Fatalf("CloseNoChange err = %v, want it to list a commit", err)
			}
		})
	}
}

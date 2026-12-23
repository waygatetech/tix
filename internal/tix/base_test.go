package tix

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// claimRepo is a claimed, planned ticket in a project whose repo is on main.
func claimRepo(t *testing.T) (id, repo string, run func(dir string, args ...string)) {
	t.Helper()
	setupTestDB(t)
	t.Setenv("HOME", t.TempDir())
	if _, err := CreateProject(Project{Name: "app", Key: "ap"}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	id, err := Add("scoped", "", 1, "app", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	repo, run = gitRepo(t)
	if _, err := db.Exec(`UPDATE projects SET repo_path = ? WHERE name = 'app'`, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := Claim(id); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	planTicket(t, id, repo, "ap")
	return id, repo, run
}

// planTicket indexes a tier 0 plan for id from the repo's plans directory.
func planTicket(t *testing.T, id, repo, key string) {
	t.Helper()
	ref := FormatID(key, id, nil)
	writeFile(t, filepath.Join(repo, "plans", ref+".md"), "---\nticket: "+ref+"\npaths: [\"internal/**\"]\n---\n")
	if _, err := IndexPlan(context.Background(), id, ""); err != nil {
		t.Fatalf("IndexPlan: %v", err)
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestGatesFromClaimBase(t *testing.T) {
	commitStray := func(t *testing.T, repo string, run func(string, ...string)) {
		writeFile(t, filepath.Join(repo, "stray.txt"), "committed on main\n")
		run(repo, "add", "stray.txt")
		run(repo, "commit", "-q", "-m", "stray")
	}
	tests := []struct {
		name    string
		change  func(t *testing.T, repo string, run func(string, ...string))
		want    []string
		wantErr string
	}{
		{name: "commit on main after claim", change: commitStray, want: []string{"stray.txt"}},
		{
			name: "reclaim keeps the earliest base",
			change: func(t *testing.T, repo string, run func(string, ...string)) {
				commitStray(t, repo, run)
				id := onlyTicketID(t)
				if _, err := db.Exec(`UPDATE tickets SET status = 'open' WHERE id = ?`, id); err != nil {
					t.Fatal(err)
				}
				if _, err := Claim(id); err != nil {
					t.Fatalf("Claim: %v", err)
				}
			},
			want: []string{"stray.txt"},
		},
		{
			name: "rebased base",
			change: func(t *testing.T, repo string, run func(string, ...string)) {
				run(repo, "commit", "-q", "--amend", "-m", "rewritten")
			},
			wantErr: "not in the history",
		},
		{
			name: "missing base",
			change: func(t *testing.T, repo string, run func(string, ...string)) {
				run(repo, "commit", "-q", "--amend", "-m", "rewritten")
				run(repo, "reflog", "expire", "--expire=now", "--all")
				run(repo, "gc", "-q", "--prune=now")
			},
			wantErr: "is missing",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, repo, run := claimRepo(t)
			tt.change(t, repo, run)

			result, err := Check(context.Background(), id, "main")
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Check: %v", err)
				}
				if !slices.Equal(result.OutOfScope, tt.want) {
					t.Fatalf("OutOfScope = %v, want %v", result.OutOfScope, tt.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Check error = %v, want %q", err, tt.wantErr)
			}
			err = RunDone(context.Background(), id, "")
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("RunDone error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestCheckWorktreeCutBeforeDirectCommit(t *testing.T) {
	id, repo, run := claimRepo(t)
	ref := FormatID("ap", id, nil)
	run(repo, "worktree", "add", "-q", filepath.Join(worktreesDir, ref), "-b", ref)
	writeFile(t, filepath.Join(repo, worktreesDir, ref, "plans", ref+".md"),
		"---\nticket: "+ref+"\npaths: [\"internal/**\"]\n---\n")

	// Another ticket merges, then someone commits straight to main.
	run(repo, "checkout", "-q", "-b", "other")
	writeFile(t, filepath.Join(repo, "merged.txt"), "another ticket\n")
	run(repo, "add", "merged.txt")
	run(repo, "commit", "-q", "-m", "other work")
	run(repo, "checkout", "-q", "main")
	run(repo, "merge", "-q", "--no-ff", "-m", "merge other", "other")
	writeFile(t, filepath.Join(repo, "stray.txt"), "committed on main\n")
	writeFile(t, filepath.Join(repo, conceptsFile), "sneaked:\n  module: x\n")
	run(repo, "add", "stray.txt", conceptsFile)
	run(repo, "commit", "-q", "-m", "direct")

	result, err := Check(context.Background(), id, "main")
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if want := []string{"stray.txt"}; !slices.Equal(result.OutOfScope, want) {
		t.Errorf("OutOfScope = %v, want %v", result.OutOfScope, want)
	}
	if want := []string{"sneaked"}; !slices.Equal(result.UndeclaredConcepts, want) {
		t.Errorf("UndeclaredConcepts = %v, want %v", result.UndeclaredConcepts, want)
	}
}

func TestDoneVerifiesAgainstDefaultBranch(t *testing.T) {
	tests := []struct {
		name    string
		onMain  bool
		wantErr string
	}{
		{name: "base on main only", onMain: true},
		{name: "base on the checked out branch only", wantErr: "not in the history"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, repo, run := claimRepo(t)
			ref := FormatID("ap", id, nil)
			// The ticket's worktree shares no commit with the claim base.
			run(repo, "worktree", "add", "-q", "--orphan", "-b", ref, filepath.Join(worktreesDir, ref))
			tree := filepath.Join(repo, worktreesDir, ref)
			run(tree, "commit", "-q", "--allow-empty", "-m", "unrelated")
			writeFile(t, filepath.Join(tree, "plans", ref+".md"),
				"---\nticket: "+ref+"\npaths: [\"internal/**\"]\n---\n")
			run(repo, "checkout", "-q", "-b", "elsewhere")
			if !tt.onMain {
				// Move the base off main and onto the main checkout's branch.
				run(repo, "branch", "-q", "-f", "main", ref)
			}

			err := RunDone(context.Background(), id, "")
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("RunDone: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("RunDone error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func onlyTicketID(t *testing.T) string {
	t.Helper()
	var id string
	if err := db.QueryRow(`SELECT id FROM tickets`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestDoneHookSeesBase(t *testing.T) {
	id, repo, run := claimRepo(t)
	want, err := projectHead(context.Background(), "app")
	if err != nil || want == "" {
		t.Fatalf("projectHead = %q, %v", want, err)
	}
	run(repo, "commit", "-q", "--allow-empty", "-m", "later")
	seen := filepath.Join(t.TempDir(), "seen")
	writeFile(t, filepath.Join(repo, tixDirName, "done-hook"), "#!/bin/sh\nprintf %s \"$TIX_BASE_SHA\" >"+seen+"\n")
	t.Setenv(baseEnv, "inherited")

	if err := RunDone(context.Background(), id, ""); err != nil {
		t.Fatalf("RunDone: %v", err)
	}
	got, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("TIX_BASE_SHA = %q, want %q", got, want)
	}
}

func TestClaimWithoutBaseAndOverCap(t *testing.T) {
	tests := []struct {
		name string
		repo func(t *testing.T) string
	}{
		{"no repo_path", func(t *testing.T) string { return "" }},
		{"not a git checkout", func(t *testing.T) string { return t.TempDir() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupTestDB(t)
			t.Setenv("TIX_MAX_ACTIVE", "1")
			newProjects(t, "app")
			if _, err := db.Exec(`UPDATE projects SET repo_path = ?`, tt.repo(t)); err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, title := range []string{"first", "second"} {
				id, err := Add(title, "", 1, "app", nil)
				if err != nil {
					t.Fatalf("Add: %v", err)
				}
				ids = append(ids, id)
			}
			if _, err := Claim(ids[0]); err != nil {
				t.Fatalf("Claim: %v", err)
			}
			if _, err := Claim(ids[1]); err == nil {
				t.Fatal("Claim past the cap succeeded")
			}
			if _, err := ClaimOverCap(ids[1]); err != nil {
				t.Fatalf("ClaimOverCap: %v", err)
			}
			events, err := Events(ids[1])
			if err != nil {
				t.Fatal(err)
			}
			last := events[len(events)-1]
			if last.Event != "claim" || string(last.Data) != `{"status":"in_progress"}` {
				t.Fatalf("last event = %s %s, want a claim with no base", last.Event, last.Data)
			}
		})
	}
}

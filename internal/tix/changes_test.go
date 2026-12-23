package tix

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

type gitRun = func(dir string, args ...string)

func commitFile(t *testing.T, run gitRun, dir, name string) {
	t.Helper()
	writeFile(t, filepath.Join(dir, name), name+"\n")
	run(dir, "add", name)
	run(dir, "commit", "-q", "-m", name)
}

// unplannedTicket is a claimed ticket with no plan in a git-backed project.
func unplannedTicket(t *testing.T) (id, ref, repo string, run gitRun) {
	t.Helper()
	setupTestDB(t)
	t.Setenv("HOME", t.TempDir())
	repo, run = gitRepo(t)
	if _, err := CreateProject(Project{Name: "app", Key: "ap", RepoPath: repo}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	id, err := Add("unplanned", "", 1, "app", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := Claim(id); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	return id, FormatID("ap", id, nil), repo, run
}

func ticketStatus(t *testing.T, id string) string {
	t.Helper()
	ticket, err := Show(id)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	return ticket.Status
}

func TestUnplannedTicketGates(t *testing.T) {
	tests := []struct {
		name    string
		change  func(t *testing.T, ref, repo string, run gitRun)
		changed bool
	}{
		{name: "unchanged", change: func(*testing.T, string, string, gitRun) {}},
		{name: "commit", changed: true, change: func(t *testing.T, _, repo string, run gitRun) {
			commitFile(t, run, repo, "work.txt")
		}},
		{name: "empty commit", changed: true, change: func(_ *testing.T, _, repo string, run gitRun) {
			run(repo, "commit", "-q", "--allow-empty", "-m", "empty")
		}},
		{name: "modified file", changed: true, change: func(t *testing.T, _, repo string, _ gitRun) {
			writeFile(t, filepath.Join(repo, "README.md"), "edited\n")
		}},
		{name: "untracked file", changed: true, change: func(t *testing.T, _, repo string, _ gitRun) {
			writeFile(t, filepath.Join(repo, "new.txt"), "new\n")
		}},
		{name: "go.mod is not exempt by default", changed: true, change: func(t *testing.T, _, repo string, _ gitRun) {
			writeFile(t, filepath.Join(repo, "go.mod"), "module x\n")
		}},
		{name: "hooks directory and worktrees", change: func(t *testing.T, ref, repo string, run gitRun) {
			writeFile(t, filepath.Join(repo, tixDirName, "note"), "local\n")
			run(repo, "worktree", "add", "-q", filepath.Join(worktreesDir, "ap-other"), "-b", "ap-other")
		}},
		{name: "another ticket's merge", change: func(t *testing.T, _, repo string, run gitRun) {
			run(repo, "checkout", "-q", "-b", "ap-other")
			commitFile(t, run, repo, "theirs.txt")
			run(repo, "checkout", "-q", "main")
			run(repo, "merge", "-q", "--no-ff", "-m", "merge other", "ap-other")
		}},
		{name: "own merged branch", changed: true, change: func(t *testing.T, ref, repo string, run gitRun) {
			run(repo, "checkout", "-q", "-b", ref)
			commitFile(t, run, repo, "mine.txt")
			run(repo, "checkout", "-q", "main")
			run(repo, "merge", "-q", "--no-ff", "-m", "merge mine", ref)
		}},
		{name: "commit in own worktree", changed: true, change: func(t *testing.T, ref, repo string, run gitRun) {
			tree := filepath.Join(repo, worktreesDir, ref)
			run(repo, "worktree", "add", "-q", tree, "-b", ref)
			commitFile(t, run, tree, "mine.txt")
		}},
		{name: "main checkout edits beside a clean worktree", change: func(t *testing.T, ref, repo string, run gitRun) {
			run(repo, "worktree", "add", "-q", filepath.Join(worktreesDir, ref), "-b", ref)
			writeFile(t, filepath.Join(repo, "README.md"), "someone else\n")
		}},
	}
	closers := []struct {
		name  string
		close func(context.Context, string, string) error
	}{
		{"done", RunDone},
		{"close no-change", CloseNoChange},
	}
	for _, tt := range tests {
		for _, closer := range closers {
			t.Run(tt.name+"/"+closer.name, func(t *testing.T) {
				id, ref, repo, run := unplannedTicket(t)
				tt.change(t, ref, repo, run)

				err := closer.close(context.Background(), id, "")
				if !tt.changed {
					if err != nil || ticketStatus(t, id) != "done" {
						t.Fatalf("err = %v, status = %s, want done", err, ticketStatus(t, id))
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "tix plan ap-") {
					t.Fatalf("err = %v, want it to name tix plan", err)
				}
				if got := ticketStatus(t, id); got != "in_progress" {
					t.Fatalf("status = %s, want in_progress", got)
				}
			})
		}
	}
}

func TestRequiredGates(t *testing.T) {
	tests := []struct {
		name    string
		hooks   []string
		wantErr string
	}{
		{name: "no hooks", wantErr: "no plan-hook"},
		{name: "no done hook", hooks: []string{"plan-hook"}, wantErr: ".tix/done-hook"},
		{name: "both hooks", hooks: []string{"plan-hook", "done-hook"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, _, repo, run := unplannedTicket(t)
			planTicket(t, id, repo, "ap")
			commitFile(t, run, repo, "internal.txt")
			for _, name := range tt.hooks {
				writeFile(t, filepath.Join(repo, tixDirName, name), "#!/bin/sh\n")
			}
			if _, err := SetGatesRequired("app", true); err != nil {
				t.Fatalf("SetGatesRequired: %v", err)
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

func TestEditStatus(t *testing.T) {
	tests := []struct {
		name    string
		from    string
		to      string
		wantErr string
		claims  int
	}{
		{name: "done is refused", from: "in_progress", to: "done", wantErr: "tix close"},
		{name: "done may be resent", from: "done", to: "done"},
		{name: "starting work records a claim", from: "open", to: "in_progress", claims: 1},
		{name: "already started", from: "in_progress", to: "in_progress"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupTestDB(t)
			repo, _ := gitRepo(t)
			if _, err := CreateProject(Project{Name: "app", Key: "ap", RepoPath: repo}); err != nil {
				t.Fatalf("CreateProject: %v", err)
			}
			id, err := Add("edited", "", 1, "app", nil)
			if err != nil {
				t.Fatalf("Add: %v", err)
			}
			if _, err := db.Exec(`UPDATE tickets SET status = ?`, tt.from); err != nil {
				t.Fatal(err)
			}

			_, err = Edit(id, EditOptions{Status: &tt.to})
			if tt.wantErr == "" && err != nil {
				t.Fatalf("Edit: %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("Edit error = %v, want %q", err, tt.wantErr)
			}
			events, err := Events(id)
			if err != nil {
				t.Fatalf("Events: %v", err)
			}
			claims := 0
			for _, event := range events {
				if event.Event == "claim" {
					claims++
				}
			}
			if claims != tt.claims {
				t.Fatalf("claim events = %d, want %d", claims, tt.claims)
			}
			base, err := ClaimBase(id)
			if err != nil || (base != "") != (tt.claims > 0) {
				t.Fatalf("ClaimBase = %q, %v", base, err)
			}
		})
	}
}

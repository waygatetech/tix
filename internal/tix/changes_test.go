package tix

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type gitRun = func(dir string, args ...string)

// closers are the two ways to close a ticket, which detect the same changes.
var closers = []struct {
	name  string
	close func(context.Context, string, string) error
}{{"done", RunDone}, {"close no-change", CloseNoChange}}

// changeRepo is a claimed, unplanned ticket in a project whose repo is on main.
func changeRepo(t *testing.T) (id, ref, repo string, run gitRun) {
	t.Helper()
	setupTestDB(t)
	t.Setenv("HOME", t.TempDir())
	newProjects(t, "app")
	repo, run = gitRepo(t)
	if _, err := SetRepoPath("app", repo); err != nil {
		t.Fatalf("SetRepoPath: %v", err)
	}
	id, err := Add("change", "", 1, "app", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := Claim(id); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	prefix, err := PrefixFor("app")
	if err != nil {
		t.Fatalf("PrefixFor: %v", err)
	}
	return id, FormatID(prefix, id, nil), repo, run
}

func commitFile(t *testing.T, run gitRun, dir, name string) {
	t.Helper()
	writeFile(t, filepath.Join(dir, name), "new\n")
	run(dir, "add", name)
	run(dir, "commit", "-q", "-m", "add "+name)
}

func addWorktree(run gitRun, repo, ref string) string {
	tree := filepath.Join(repo, worktreesDir, ref)
	run(repo, "worktree", "add", "-q", tree, "-b", ref)
	return tree
}

func requireStatus(t *testing.T, id, want string) {
	t.Helper()
	ticket, err := Show(id)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if ticket.Status != want {
		t.Fatalf("status = %q, want %q", ticket.Status, want)
	}
}

func TestUnplannedChanges(t *testing.T) {
	type change = func(t *testing.T, ref, repo string, run gitRun)
	write := func(name string) change {
		return func(t *testing.T, _, repo string, _ gitRun) { writeFile(t, filepath.Join(repo, name), "new\n") }
	}
	tests := []struct {
		name   string
		change change
		found  string // file the change touches; "" means it is not the ticket's change
	}{
		{"nothing", func(*testing.T, string, string, gitRun) {}, ""},
		{"commit on main", func(t *testing.T, _, repo string, run gitRun) { commitFile(t, run, repo, "a.go") }, "a.go"},
		{"modified file", write("README.md"), "README.md"},
		{"untracked file", write("new.txt"), "new.txt"},
		{"staged file", func(t *testing.T, _, repo string, run gitRun) {
			writeFile(t, filepath.Join(repo, "staged.txt"), "new\n")
			run(repo, "add", "staged.txt")
		}, "staged.txt"},
		{"go.mod", write("go.mod"), "go.mod"},
		{"exempt go.mod", func(t *testing.T, _, repo string, _ gitRun) {
			writeFile(t, filepath.Join(repo, ".tix", "check-exempt"), "go.mod\n")
			writeFile(t, filepath.Join(repo, "go.mod"), "module x\n")
		}, ""},
		{"untracked under .tix", write(".tix/notes"), ""},
		{"another ticket's worktree", func(t *testing.T, _, repo string, run gitRun) {
			write("wip.txt")(t, "", addWorktree(run, repo, "ap-other"), run)
		}, ""},
		{"untracked in own worktree", func(t *testing.T, ref, repo string, run gitRun) {
			write("tree.txt")(t, ref, addWorktree(run, repo, ref), run)
		}, "tree.txt"},
		{"commit in own worktree", func(t *testing.T, ref, repo string, run gitRun) {
			commitFile(t, run, addWorktree(run, repo, ref), "tree.go")
		}, "tree.go"},
		{"commit on own branch without worktree", func(t *testing.T, ref, repo string, run gitRun) {
			run(repo, "checkout", "-q", "-b", ref)
			commitFile(t, run, repo, "branch.go")
			run(repo, "checkout", "-q", "main")
		}, "branch.go"},
		{"commit on default branch beside own worktree", func(t *testing.T, ref, repo string, run gitRun) {
			addWorktree(run, repo, ref)
			commitFile(t, run, repo, "direct.go")
		}, "direct.go"},
		{"dirty main checkout beside own worktree", func(t *testing.T, ref, repo string, run gitRun) {
			addWorktree(run, repo, ref)
			write("elsewhere.txt")(t, ref, repo, run)
		}, ""},
		{"another branch merged into main", func(t *testing.T, _, repo string, run gitRun) {
			run(repo, "checkout", "-q", "-b", "other")
			commitFile(t, run, repo, "other.go")
			run(repo, "checkout", "-q", "main")
			run(repo, "merge", "-q", "--no-ff", "-m", "merge other", "other")
		}, ""},
	}
	for _, tt := range tests {
		for _, c := range closers {
			t.Run(c.name+"/"+tt.name, func(t *testing.T) {
				id, ref, repo, run := changeRepo(t)
				tt.change(t, ref, repo, run)

				err := c.close(context.Background(), id, "")
				if tt.found == "" {
					if err != nil {
						t.Fatalf("err = %v, want the ticket closed", err)
					}
					requireStatus(t, id, "done")
					return
				}
				if err == nil {
					t.Fatal("closed a ticket with a change")
				}
				requireStatus(t, id, "in_progress")
				if c.name == "done" {
					if !strings.Contains(err.Error(), "tix plan") {
						t.Fatalf("err = %v, want it to name `tix plan`", err)
					}
					return
				}
				// What was found may be listed as a file or as a commit.
				sha, shaErr := git(context.Background(), repo, "log", "--all", "-1", "--format=%h", "--", tt.found)
				if shaErr != nil {
					t.Fatal(shaErr)
				}
				sha = strings.TrimSpace(sha)
				if !strings.Contains(err.Error(), tt.found) && (sha == "" || !strings.Contains(err.Error(), sha[:7])) {
					t.Fatalf("err = %v, want it to list %s or commit %s", err, tt.found, sha)
				}
			})
		}
	}
}

func TestCloseNoChangeRunsNoHooks(t *testing.T) {
	for _, gates := range []bool{false, true} {
		t.Run(map[bool]string{false: "gates off", true: "gates required"}[gates], func(t *testing.T) {
			id, _, repo, _ := changeRepo(t)
			ran := filepath.Join(t.TempDir(), "ran")
			for _, name := range []string{"done-hook", "plan-hook"} {
				writeFile(t, filepath.Join(repo, ".tix", name), "#!/bin/sh\ntouch '"+ran+"'\nexit 1\n")
			}
			if gates {
				if _, err := SetGatesRequired("app", true); err != nil {
					t.Fatalf("SetGatesRequired: %v", err)
				}
			}
			if err := CloseNoChange(context.Background(), id, ""); err != nil {
				t.Fatalf("CloseNoChange: %v", err)
			}
			requireStatus(t, id, "done")
			if _, err := os.Stat(ran); !os.IsNotExist(err) {
				t.Fatalf("a hook ran (stat err = %v)", err)
			}
		})
	}
}

func TestClaimBaseForNoPlan(t *testing.T) {
	tests := []struct {
		name  string
		git   bool
		claim string // "claim", "edit", or "none": claimed before the project had a repo
		ok    bool
	}{
		{"non-git project", false, "claim", true},
		{"edit to in_progress records the base", true, "edit", true},
		{"git repo without a claim commit", true, "none", false},
	}
	for _, tt := range tests {
		for _, c := range closers {
			t.Run(c.name+"/"+tt.name, func(t *testing.T) {
				setupTestDB(t)
				t.Setenv("HOME", t.TempDir())
				newProjects(t, "app")
				repo := t.TempDir()
				if tt.git {
					repo, _ = gitRepo(t)
				}
				setRepo := func() {
					if _, err := SetRepoPath("app", repo); err != nil {
						t.Fatalf("SetRepoPath: %v", err)
					}
				}
				if tt.claim != "none" {
					setRepo()
				}
				id, err := Add("change", "", 1, "app", nil)
				if err != nil {
					t.Fatalf("Add: %v", err)
				}
				if tt.claim == "edit" {
					status := "in_progress"
					_, err = Edit(id, EditOptions{Status: &status})
					if base, baseErr := ClaimBase(id); baseErr != nil || base == "" {
						t.Fatalf("ClaimBase = %q, %v, want the commit at the edit", base, baseErr)
					}
				} else {
					_, err = Claim(id)
				}
				if err != nil {
					t.Fatalf("claiming: %v", err)
				}
				setRepo()

				err = c.close(context.Background(), id, "")
				// Without git, close --no-change cannot verify and sends the
				// caller to done.
				ok := tt.ok && (tt.git || c.name == "done")
				if (err == nil) != ok {
					t.Fatalf("err = %v, want success %v", err, ok)
				}
				if !ok {
					requireStatus(t, id, "in_progress")
					if c.name == "done" && !strings.Contains(err.Error(), "tix plan") {
						t.Fatalf("err = %v, want it to name `tix plan`", err)
					}
				}
			})
		}
	}
}

func TestDonePlannedAndGates(t *testing.T) {
	tests := []struct {
		name     string
		gates    bool
		doneHook string // "repo", "home", or "" for none
		planHook string
		missing  string // hook the error names; "" means done succeeds
	}{
		{"gates off without hooks", false, "", "", ""},
		{"hooks in repo", true, "repo", "repo", ""},
		{"hooks in home", true, "home", "home", ""},
		{"one hook in each", true, "repo", "home", ""},
		{"no done hook", true, "", "repo", ".tix/done-hook"},
		{"no plan hook", true, "repo", "", ".tix/plan-hook"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, ref, repo, run := changeRepo(t)
			key, _, _ := strings.Cut(ref, "-")
			dirs := map[string]string{"repo": repo, "home": os.Getenv("HOME")}
			hooks := []struct{ name, at, body string }{
				{"done-hook", tt.doneHook, "exit 0"},
				{"plan-hook", tt.planHook, `cat >/dev/null; echo '{"tier":0}'`},
			}
			// With gates required, both hooks are installed for planning and
			// the missing one is removed afterwards.
			for _, h := range hooks {
				if tt.gates || h.at != "" {
					dir := dirs[h.at]
					if dir == "" {
						dir = repo
					}
					writeFile(t, filepath.Join(dir, ".tix", h.name), "#!/bin/sh\n"+h.body+"\n")
				}
			}
			if tt.gates {
				if _, err := SetGatesRequired("app", true); err != nil {
					t.Fatalf("SetGatesRequired: %v", err)
				}
			}
			planTicket(t, id, repo, key)
			for _, h := range hooks {
				if tt.gates && h.at == "" {
					if err := os.Remove(filepath.Join(repo, ".tix", h.name)); err != nil {
						t.Fatal(err)
					}
				}
			}
			commitFile(t, run, repo, "committed.go")
			writeFile(t, filepath.Join(repo, "README.md"), "modified\n")
			writeFile(t, filepath.Join(repo, "untracked.txt"), "new\n")

			err := RunDone(context.Background(), id, "")
			if tt.missing == "" {
				if err != nil {
					t.Fatalf("RunDone: %v", err)
				}
				requireStatus(t, id, "done")
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.missing) {
				t.Fatalf("RunDone err = %v, want it to name %s", err, tt.missing)
			}
			requireStatus(t, id, "in_progress")
		})
	}
}

func TestEditStatusDone(t *testing.T) {
	tests := []struct {
		name string
		from string
		ok   bool
	}{
		{"open ticket", "open", false},
		{"claimed ticket", "in_progress", false},
		{"already done ticket", "done", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupTestDB(t)
			t.Setenv("HOME", t.TempDir())
			newProjects(t, "app")
			id, err := Add("change", "", 1, "app", nil)
			if err != nil {
				t.Fatalf("Add: %v", err)
			}
			if tt.from != "open" {
				if _, err := Claim(id); err != nil {
					t.Fatalf("Claim: %v", err)
				}
			}
			if tt.from == "done" {
				if err := RunDone(context.Background(), id, ""); err != nil {
					t.Fatalf("RunDone: %v", err)
				}
			}
			status, title := "done", "renamed"
			_, err = Edit(id, EditOptions{Status: &status, Title: &title})
			if tt.ok {
				if err != nil {
					t.Fatalf("Edit: %v", err)
				}
				requireStatus(t, id, "done")
				return
			}
			if err == nil || !strings.Contains(err.Error(), "tix done") || !strings.Contains(err.Error(), "tix close") {
				t.Fatalf("Edit err = %v, want it to name `tix done` and `tix close`", err)
			}
			requireStatus(t, id, tt.from)
			if ticket, err := Show(id); err != nil || ticket.Title != "change" {
				t.Fatalf("title = %q, %v, want the refused edit to change nothing", ticket.Title, err)
			}
		})
	}
}

func TestMigrationLeavesDoneTickets(t *testing.T) {
	const id = "a3f9b2c1-0000-4000-8000-000000000001"
	const plan = `{"review":{"tier":1,"state":"approved"}}`
	// 15 is the schema version before this feature.
	seedLegacyDB(t, 15, `INSERT INTO projects (name) VALUES ('app');
		INSERT INTO tickets (id, title, body, status, priority, project, created_at, updated_at, plan, actual_lines)
		VALUES ('`+id+`', 'old', 'body', 'done', 1, 'app', '2026-01-01 00:00:00', '2026-01-02 00:00:00', '`+plan+`', 7);`)

	var got string
	var events int
	if err := db.QueryRow(`SELECT concat_ws('|', title, body, status, priority, datetime(updated_at), plan, actual_lines),
		(SELECT COUNT(*) FROM ticket_events) FROM tickets WHERE id = ?`, id).Scan(&got, &events); err != nil {
		t.Fatal(err)
	}
	if want := "old|body|done|1|2026-01-02 00:00:00|" + plan + "|7"; got != want || events != 0 {
		t.Fatalf("row = %q with %d events, want %q with none", got, events, want)
	}
}

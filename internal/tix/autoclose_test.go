package tix

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestParentAutoClose(t *testing.T) {
	claim := func(t *testing.T, id string) {
		t.Helper()
		if _, err := Claim(id); err != nil {
			t.Fatalf("Claim: %v", err)
		}
	}
	edit := func(t *testing.T, id, status string) {
		t.Helper()
		if _, err := Edit(id, EditOptions{Status: &status}); err != nil {
			t.Fatalf("Edit status %s: %v", status, err)
		}
	}
	write := func(t *testing.T, path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}
	remove := func(t *testing.T, path string) {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatalf("Remove: %v", err)
		}
	}
	// reindex moves the approved plan to a path outside the main checkout's
	// plans directory, as a worktree would, then removes it.
	reindexElsewhere := func(t *testing.T, id, content string) {
		t.Helper()
		other := filepath.Join(t.TempDir(), "plan.md")
		write(t, other, content)
		if _, err := IndexPlan(context.Background(), id, other); err != nil {
			t.Fatalf("IndexPlan: %v", err)
		}
		if state := reviewState(t, id); state != ReviewApproved {
			t.Fatalf("review state after reindex = %s, want %s", state, ReviewApproved)
		}
		remove(t, other)
	}
	unplan := func(t *testing.T, id string) {
		t.Helper()
		if _, err := db.Exec(`UPDATE tickets SET plan = NULL WHERE id = ?`, id); err != nil {
			t.Fatalf("clearing plan: %v", err)
		}
	}

	tests := []struct {
		name string
		// setup arranges the parent, which starts open with an approved plan.
		setup     func(t *testing.T, id, path, content string)
		wantClose bool
	}{
		{"never claimed grouping ticket", func(t *testing.T, id, _, _ string) { unplan(t, id) }, true},
		{"claimed without a plan", func(t *testing.T, id, _, _ string) {
			unplan(t, id)
			claim(t, id)
		}, false},
		{"claimed by edit without a plan", func(t *testing.T, id, _, _ string) {
			unplan(t, id)
			edit(t, id, "in_progress")
		}, false},
		{"claimed then reopened", func(t *testing.T, id, _, _ string) {
			unplan(t, id)
			claim(t, id)
			edit(t, id, "open")
		}, false},
		{"claimed approved epic", func(t *testing.T, id, _, _ string) { claim(t, id) }, true},
		{"never claimed approved epic", func(t *testing.T, _, _, _ string) {}, true},
		{"plan awaiting review", func(t *testing.T, id, path, content string) {
			write(t, path, content+"more\n")
			if _, err := IndexPlan(context.Background(), id, path); err != nil {
				t.Fatalf("IndexPlan: %v", err)
			}
		}, false},
		{"plan changed on disk", func(t *testing.T, _, path, content string) {
			write(t, path, content+"more\n")
		}, false},
		{"indexed path gone, main checkout copy matches", func(t *testing.T, id, _, content string) {
			reindexElsewhere(t, id, content)
		}, true},
		{"indexed path gone, main checkout copy differs", func(t *testing.T, id, path, content string) {
			reindexElsewhere(t, id, content)
			write(t, path, content+"more\n")
		}, false},
		{"plan gone", func(t *testing.T, _, path, _ string) { remove(t, path) }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, dependency, path, content := approvedPlan(t)
			if err := Done(dependency); err != nil {
				t.Fatalf("Done(dependency): %v", err)
			}
			child, err := Add("child", "", 1, "frontend", &id)
			if err != nil {
				t.Fatalf("Add(child): %v", err)
			}
			tt.setup(t, id, path, content)

			if err := Done(child); err != nil {
				t.Fatalf("Done(child): %v", err)
			}

			parent, err := Show(id)
			if err != nil {
				t.Fatalf("Show: %v", err)
			}
			if got := parent.Status == "done"; got != tt.wantClose {
				t.Errorf("parent status = %s, want closed %v", parent.Status, tt.wantClose)
			}
			notes, err := Notes(id)
			if err != nil {
				t.Fatalf("Notes: %v", err)
			}
			if got := len(notes) == 0; got != tt.wantClose {
				t.Errorf("notes = %v, want a reason only when held", notes)
			}
		})
	}
}

// A held parent stops the climb. tix refuses nested epics now, but older
// databases can hold them.
func TestParentAutoCloseStopsAtHeldParent(t *testing.T) {
	tests := []struct {
		name  string
		claim string
		want  map[string]string
	}{
		{"nothing claimed", "", map[string]string{"parent": "done", "grandparent": "done"}},
		{"parent claimed", "parent", map[string]string{"parent": "in_progress", "grandparent": "open"}},
		{"grandparent claimed", "grandparent", map[string]string{"parent": "done", "grandparent": "in_progress"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupTestDB(t)
			newProjects(t, "acme")
			ids := map[string]string{}
			for _, name := range []string{"grandparent", "parent", "child"} {
				id, err := Add(name, "", 1, "acme", nil)
				if err != nil {
					t.Fatalf("Add(%s): %v", name, err)
				}
				ids[name] = id
			}
			for child, parent := range map[string]string{"parent": "grandparent", "child": "parent"} {
				if _, err := db.Exec(`UPDATE tickets SET parent_id = ? WHERE id = ?`, ids[parent], ids[child]); err != nil {
					t.Fatalf("setting parent: %v", err)
				}
			}
			if tt.claim != "" {
				if _, err := Claim(ids[tt.claim]); err != nil {
					t.Fatalf("Claim: %v", err)
				}
			}

			if err := Done(ids["child"]); err != nil {
				t.Fatalf("Done(child): %v", err)
			}

			for name, want := range tt.want {
				ticket, err := Show(ids[name])
				if err != nil {
					t.Fatalf("Show(%s): %v", name, err)
				}
				if ticket.Status != want {
					t.Errorf("%s status = %s, want %s", name, ticket.Status, want)
				}
			}
		})
	}
}

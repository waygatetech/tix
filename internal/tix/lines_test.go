package tix

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseNumstat(t *testing.T) {
	tests := []struct {
		name   string
		out    string
		want   int
		wantOK bool
	}{
		{"empty diff", "", 0, true},
		{"adds and deletes both count", "10\t2\tmain.go\n3\t0\tmain_test.go\n", 15, true},
		{"go.sum is excluded", "4\t1\tmain.go\n900\t12\tgo.sum\n", 5, true},
		{"go.sum only", "900\t12\tgo.sum\n", 0, true},
		{"nested lockfile is excluded", "500\t0\tweb/package-lock.json\n2\t2\tweb/app.js\n", 4, true},
		{"generated files are excluded", "300\t0\tapi/service.pb.go\n50\t0\tmodels_gen.go\n7\t1\tapi/service.go\n", 8, true},
		{"binary rows are skipped", "-\t-\tlogo.png\n1\t1\tmain.go\n", 2, true},
		{"go.mod counts", "1\t1\tgo.mod\n", 2, true},
		{"malformed row", "ten\t2\tmain.go\n", 0, false},
		{"missing path", "10\t2\n", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseNumstat(tt.out)
			if got != tt.want || ok != tt.wantOK {
				t.Fatalf("parseNumstat() = %d, %v; want %d, %v", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestDoneLines(t *testing.T) {
	repo, run := gitRepo(t, "ap-1111")
	wt := filepath.Join(repo, worktreesDir, "ap-1111")
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(wt, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The main checkout moves on after the branch point; its commits must not
	// count toward the ticket.
	if err := os.WriteFile(filepath.Join(repo, "other.txt"), []byte(strings.Repeat("x\n", 40)), 0o644); err != nil {
		t.Fatal(err)
	}
	run(repo, "add", ".")
	run(repo, "commit", "-q", "-m", "main moves on")

	write("go.sum", strings.Repeat("sum\n", 100))
	run(wt, "add", ".")
	run(wt, "commit", "-q", "-m", "sum only")

	ctx := context.Background()
	clean := &doneCommit{}

	tests := []struct {
		name    string
		mainDir string
		dir     string
		commit  *doneCommit
		prep    func()
		want    *int
	}{
		{"go.sum only change is zero", repo, wt, clean, nil, intPtr(0)},
		{"tests and code count", repo, wt, clean, func() {
			write("a.go", "package a\n\nfunc A() {}\n")
			write("a_test.go", "package a\n")
			run(wt, "add", ".")
			run(wt, "commit", "-q", "-m", "code")
		}, intPtr(4)},
		{"main checkout leaves it null", repo, repo, clean, nil, nil},
		{"dirty worktree leaves it null", repo, wt, &doneCommit{Dirty: true}, nil, nil},
		{"no commit info leaves it null", repo, wt, nil, nil, nil},
		{"not a git checkout leaves it null", t.TempDir(), t.TempDir(), clean, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.prep != nil {
				tt.prep()
			}
			got := doneLines(ctx, tt.mainDir, tt.dir, tt.commit)
			switch {
			case got == nil && tt.want == nil:
			case got == nil || tt.want == nil || *got != *tt.want:
				t.Fatalf("doneLines() = %v, want %v", deref(got), deref(tt.want))
			}
		})
	}
}

func intPtr(n int) *int { return &n }

func deref(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestEstimatedLines(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	tests := []struct {
		name      string
		estimate  *int
		wantErr   bool
		wantValue *int
	}{
		{"recorded", intPtr(120), false, intPtr(120)},
		{"zero is a real estimate", intPtr(0), false, intPtr(0)},
		{"omitted stays null", nil, false, nil},
		{"negative is rejected", intPtr(-1), true, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := AddEstimated("sized", "body", 2, "acme", nil, nil, tt.estimate)
			if (err != nil) != tt.wantErr {
				t.Fatalf("AddEstimated() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			ticket, err := Show(id)
			if err != nil {
				t.Fatalf("Show: %v", err)
			}
			if got := deref(ticket.EstimatedLines); got != deref(tt.wantValue) {
				t.Fatalf("EstimatedLines = %v, want %v", got, deref(tt.wantValue))
			}
			if ticket.ActualLines != nil {
				t.Fatalf("ActualLines = %d, want nil before done", *ticket.ActualLines)
			}
		})
	}
}

func TestCloseTicketRecordsActualLines(t *testing.T) {
	setupTestDB(t)
	newProjects(t, "acme")

	tests := []struct {
		name   string
		actual *int
	}{
		{"measured", intPtr(42)},
		{"unmeasured", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := Add("work", "body", 2, "acme", nil)
			if err != nil {
				t.Fatalf("Add: %v", err)
			}
			if err := closeTicket(id, nil, nil, tt.actual); err != nil {
				t.Fatalf("closeTicket: %v", err)
			}
			ticket, err := Show(id)
			if err != nil {
				t.Fatalf("Show: %v", err)
			}
			if got := deref(ticket.ActualLines); got != deref(tt.actual) {
				t.Fatalf("ActualLines = %v, want %v", got, deref(tt.actual))
			}
		})
	}
}

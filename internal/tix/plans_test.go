package tix

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestIndexPlan(t *testing.T) {
	setupTestDB(t)
	t.Setenv("HOME", t.TempDir())
	repo := t.TempDir()
	if _, err := CreateProject(Project{Name: "frontend", Key: "fe", RepoPath: repo}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	id64, err := Add("plan me", "", 1, "frontend", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	id := id64
	ref := FormatID("fe", id, nil)
	if err := os.MkdirAll(filepath.Join(repo, "plans"), 0o755); err != nil {
		t.Fatal(err)
	}
	defaultPath := filepath.Join(repo, "plans", ref+".md")
	if _, err := db.Exec(`UPDATE tickets SET legacy_id = 47 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		front   string
		wantErr string
	}{
		{"no frontmatter", "", "no frontmatter"},
		{"unclosed", "---\nticket: " + ref + "\n", "not closed"},
		{"extension field passes", "---\nticket: " + ref + "\ntests: [x]\n---\n", ""},
		{"wrong ticket", "---\nticket: fe-99999\n---\n", "plan is for ticket"},
		{"short prefix", "---\nticket: fe-" + id[:4] + "\n---\n", ""},
		{"legacy number", "---\nticket: fe-47\n---\n", ""},
		{"bare ticket", "---\nticket: \"" + strings.TrimPrefix(ref, "fe-") + "\"\n---\n", "plan is for ticket"},
		{"valid", "---\nticket: " + ref + "\nconcepts: [auth]\npaths: [cmd/*.go]\ndecisions:\n  - q: which?\n    options: [a, b]\n    recommend: a\n    why: simpler\n---\nbody\n", ""},
		{"reindex replaces", "---\nticket: " + ref + "\nconcepts: [billing]\n---\n", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(defaultPath, []byte(tc.front+"body\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := IndexPlan(context.Background(), id, "")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("IndexPlan() error = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("IndexPlan(): %v", err)
			}
		})
	}

	ticket, err := Show(id)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if ticket.Plan == nil || ticket.Plan.Path != defaultPath || !reflect.DeepEqual(ticket.Plan.Concepts, []string{"billing"}) || ticket.Plan.Decisions != nil {
		t.Fatalf("Show().Plan = %#v, want reindexed plan at %s", ticket.Plan, defaultPath)
	}
}

func TestPlanHookReview(t *testing.T) {
	setupTestDB(t)
	t.Setenv("HOME", t.TempDir())
	repo := t.TempDir()
	if _, err := CreateProject(Project{Name: "frontend", Key: "fe", RepoPath: repo}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	id64, err := Add("plan me", "", 1, "frontend", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	id := id64
	for _, dir := range []string{"plans", ".tix"} {
		if err := os.MkdirAll(filepath.Join(repo, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	planPath := filepath.Join(repo, "plans", FormatID("fe", id, nil)+".md")
	front := "---\nticket: " + FormatID("fe", id, nil) + "\n"
	hook := filepath.Join(repo, ".tix", "plan-hook")

	// Steps run in order: each builds on the review state the last one left.
	steps := []struct {
		name      string
		output    string // hook stdout; "" means run tix approve instead
		wantErr   string
		wantTier  int
		wantState string
		noAccept  bool // write the plan without acceptance criteria
	}{
		{"tier 1 awaits review", `{"tier":1,"reason":"decisions"}`, "", 1, ReviewAwaiting, false},
		{"approve", "", "", 1, ReviewApproved, false},
		{"same tier keeps approval", `{"tier":1}`, "", 1, ReviewApproved, false},
		{"rising tier resets approval", `{"tier":2}`, "", 2, ReviewAwaiting, false},
		{"tier 1+ without acceptance rejected", `{"tier":1}`, "need acceptance criteria", 2, ReviewAwaiting, true},
		{"malformed hook output", `nope`, "parsing plan hook", 2, ReviewAwaiting, false},
		{"out of range tier", `{"tier":3}`, "tier from 0 to 2", 2, ReviewAwaiting, false},
		{"tier 0 proceeds without acceptance", `{"tier":0}`, "", 0, "", true},
		{"approve with nothing awaiting", "", "no plan awaiting review", 0, "", false},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			plan := front + "acceptance: [it works]\n---\n"
			if step.noAccept {
				plan = front + "---\n"
			}
			if err := os.WriteFile(planPath, []byte(plan), 0o644); err != nil {
				t.Fatal(err)
			}
			if step.output == "" {
				_, err = Approve(context.Background(), id, "")
			} else {
				script := "#!/bin/sh\ncat >/dev/null\necho '" + step.output + "'\n"
				if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
					t.Fatal(err)
				}
				_, err = IndexPlan(context.Background(), id, "")
			}
			if step.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if step.wantErr != "" && (err == nil || !strings.Contains(err.Error(), step.wantErr)) {
				t.Fatalf("error = %v, want containing %q", err, step.wantErr)
			}
			ticket, err := Show(id)
			if err != nil {
				t.Fatalf("Show: %v", err)
			}
			if got := ticket.Plan.Review; got == nil || got.Tier != step.wantTier || got.State != step.wantState {
				t.Fatalf("Review = %#v, want tier %d state %q", got, step.wantTier, step.wantState)
			}
		})
	}
}

func TestHookExtensions(t *testing.T) {
	setupTestDB(t)
	t.Setenv("HOME", t.TempDir())
	repo := t.TempDir()
	if _, err := CreateProject(Project{Name: "frontend", Key: "fe", RepoPath: repo}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	id64, err := Add("hook me", "", 1, "frontend", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	id := id64
	for _, dir := range []string{"plans", ".tix"} {
		if err := os.MkdirAll(filepath.Join(repo, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	plan := "---\nticket: " + FormatID("fe", id, nil) + "\nacceptance: [it works]\ntests: [go test]\n---\n"
	if err := os.WriteFile(filepath.Join(repo, "plans", FormatID("fe", id, nil)+".md"), []byte(plan), 0o644); err != nil {
		t.Fatal(err)
	}
	// Each hook saves its stdin and TIX_HOOK so the test can inspect them.
	writeHook := func(name, body string) {
		script := "#!/bin/sh\ncat >\"$0.in\"\necho \"$TIX_HOOK\" >\"$0.env\"\n" + body
		if err := os.WriteFile(filepath.Join(repo, ".tix", name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(repo, ".tix", name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(data))
	}
	writeHook("plan-hook", `echo '{"tier":1}'`+"\n")
	if _, err := IndexPlan(context.Background(), id, ""); err != nil {
		t.Fatalf("IndexPlan: %v", err)
	}

	steps := []struct {
		name      string
		check     func()
		hookBody  string
		wantErr   string
		wantState string
	}{
		{"plan hook sees extensions", func() {
			if got := read("plan-hook.env"); got != "plan" {
				t.Fatalf("plan hook TIX_HOOK = %q", got)
			}
			if in := read("plan-hook.in"); !strings.Contains(in, `"tests":["go test"]`) {
				t.Fatalf("plan hook stdin = %s, want tests", in)
			}
			ticket, err := Show(id)
			if err != nil {
				t.Fatal(err)
			}
			if ticket.Plan.Extra != nil {
				t.Fatalf("cached plan kept extensions: %#v", ticket.Plan.Extra)
			}
		}, "", "", ""},
		{"failing approve hook blocks", nil, "exit 1\n", "approve hook", ReviewAwaiting},
		{"passing approve hook approves", func() {
			if got := read("approve-hook.env"); got != "approve" {
				t.Fatalf("approve hook TIX_HOOK = %q", got)
			}
			in := read("approve-hook.in")
			if !strings.Contains(in, `"ticket":{`) || !strings.Contains(in, `"tests":["go test"]`) {
				t.Fatalf("approve hook stdin = %s, want ticket and plan extensions", in)
			}
		}, "exit 0\n", "", ReviewApproved},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			if step.hookBody != "" {
				writeHook("approve-hook", step.hookBody)
				_, err := Approve(context.Background(), id, "")
				if step.wantErr == "" && err != nil {
					t.Fatalf("Approve: %v", err)
				}
				if step.wantErr != "" && (err == nil || !strings.Contains(err.Error(), step.wantErr)) {
					t.Fatalf("Approve error = %v, want containing %q", err, step.wantErr)
				}
				ticket, err := Show(id)
				if err != nil {
					t.Fatal(err)
				}
				if ticket.Plan.Review.State != step.wantState {
					t.Fatalf("state = %q, want %q", ticket.Plan.Review.State, step.wantState)
				}
			}
			if step.check != nil {
				step.check()
			}
		})
	}
}

func TestDefaultPlanHookTriggers(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("the default plan hook needs jq")
	}
	hook, err := filepath.Abs("../../hooks/plan-hook")
	if err != nil {
		t.Fatal(err)
	}
	complexity := func(code string) Trigger { return Trigger{Code: code, Class: ClassComplexity} }
	judgment := func(code string) Trigger { return Trigger{Code: code, Class: ClassJudgment} }
	technical := Decision{Q: "a", Category: "technical"}
	sensitive := []Trigger{judgment("sensitive_path")}

	type test struct {
		name     string
		plan     Plan
		wantTier int
		want     []Trigger
	}
	tests := []test{
		{"nothing fires", Plan{Concepts: []string{"a"}, Paths: []string{"internal/a.go"}}, 0, nil},
		{"new concepts", Plan{NewConcepts: []string{"a"}}, 2, []Trigger{complexity("new_concepts")}},
		{"changed contracts", Plan{ContractsChanged: []string{"api"}}, 2, []Trigger{complexity("contracts_changed")}},
		{"several concepts", Plan{Concepts: []string{"a", "b"}}, 1, []Trigger{complexity("multiple_concepts")}},
		{"technical decisions", Plan{Decisions: []Decision{technical, technical}}, 1, []Trigger{complexity("open_decisions")}},
		{"one product decision", Plan{Decisions: []Decision{technical, {Q: "b", Category: "product"}}}, 1, []Trigger{judgment("open_decisions")}},
		{"uncategorized decision", Plan{Decisions: []Decision{technical, {Q: "b"}}}, 1, []Trigger{judgment("open_decisions")}},
	}
	for _, path := range []string{
		"db/migrations/**", "internal/auth/token.go", "auth", ".github/workflows/ci.yml", ".tix/**",
		".vet.yaml", ".claude/settings.json", "AGENTS.md", "docs/CLAUDE.md",
	} {
		tests = append(tests, test{"sensitive " + path, Plan{Paths: []string{"a.go", path}}, 2, sensitive})
	}
	for _, path := range []string{"internal/author.go", "oauth/x.go", ".tixrc", "MY_AGENTS.md", ".vet.yaml.example"} {
		tests = append(tests, test{"ordinary " + path, Plan{Paths: []string{path}}, 0, nil})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := runPlanHook(context.Background(), hook, tt.plan, nil)
			if err != nil {
				t.Fatalf("runPlanHook: %v", err)
			}
			if got.Tier != tt.wantTier || !slices.Equal(got.Triggers, tt.want) {
				t.Fatalf("tier %d triggers %v, want tier %d triggers %v", got.Tier, got.Triggers, tt.wantTier, tt.want)
			}
		})
	}
}

func TestPlanHookTriggerOutput(t *testing.T) {
	unclassified := []Trigger{{Code: "unclassified", Class: ClassJudgment}}
	tests := []struct {
		name    string
		output  string
		want    []Trigger
		wantErr bool
	}{
		{"tier and reason only", `{"tier":0,"reason":"fine"}`, unclassified, false},
		{"empty at tier 1", `{"tier":1,"triggers":[]}`, unclassified, false},
		{"empty at tier 0", `{"tier":0,"triggers":[]}`, nil, false},
		{"custom code", `{"tier":1,"triggers":[{"code":"large","class":"complexity"}]}`, []Trigger{{"large", ClassComplexity}}, false},
		{"missing code", `{"tier":1,"triggers":[{"class":"judgment"}]}`, nil, true},
		{"unknown class", `{"tier":1,"triggers":[{"code":"large","class":"risk"}]}`, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hook := filepath.Join(t.TempDir(), "plan-hook")
			if err := os.WriteFile(hook, []byte("#!/bin/sh\necho '"+tt.output+"'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			got, err := runPlanHook(context.Background(), hook, Plan{}, nil)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want error %v", err, tt.wantErr)
			}
			if !slices.Equal(got.Triggers, tt.want) {
				t.Fatalf("triggers = %v, want %v", got.Triggers, tt.want)
			}
		})
	}
}

func TestParsePlanDecisionCategory(t *testing.T) {
	tests := []struct {
		category string
		wantErr  bool
	}{
		{"technical", false}, {"product", false}, {"security", false},
		{"irreversible", false}, {"cosmetic", true},
	}
	for _, tt := range tests {
		t.Run(tt.category, func(t *testing.T) {
			plan, err := ParsePlan([]byte("---\nticket: ti-1\ndecisions: [{q: which, category: " + tt.category + "}]\n---\n"))
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want error %v", err, tt.wantErr)
			}
			if err == nil && plan.Decisions[0].Category != tt.category {
				t.Fatalf("category = %q, want %q", plan.Decisions[0].Category, tt.category)
			}
		})
	}
}

func TestPlanEpic(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("the default plan hook needs jq")
	}
	defaultHook, err := filepath.Abs("../../hooks/plan-hook")
	if err != nil {
		t.Fatal(err)
	}
	setupTestDB(t)
	t.Setenv("HOME", t.TempDir())
	repo := t.TempDir()
	if _, err := CreateProject(Project{Name: "frontend", Key: "fe", RepoPath: repo}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	for _, dir := range []string{"plans", ".tix"} {
		if err := os.MkdirAll(filepath.Join(repo, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The project hook saves its stdin, then defers to the default hook.
	hook := filepath.Join(repo, ".tix", "plan-hook")
	script := "#!/bin/sh\ntee \"$0.in\" | sh '" + defaultHook + "'\n"
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	add := func() string {
		id, err := Add("epic work", "", 1, "frontend", nil)
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		// In progress, so the epic's leases are live.
		if _, err := db.Exec(`UPDATE tickets SET status = 'in_progress' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	epic, child := add(), add()
	epicRef := FormatID("fe", epic, nil)
	if err := os.WriteFile(filepath.Join(repo, "plans", epicRef+".md"), []byte("---\nticket: "+epicRef+
		"\nconcepts: [auth]\nnew_concepts: [billing]\ncontracts_changed: [api]\nacceptance: [it works]\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Steps run in order against the child's plan.
	steps := []struct {
		name          string
		setup         func() error
		front         string
		wantErr       string
		wantTier      int
		wantInherited string
	}{
		{"missing epic ticket", nil, "epic: fe-999\n", "epic fe-999", 0, ""},
		{"own ticket as epic", nil, "epic: " + FormatID("fe", child, nil) + "\n", "its own ticket", 0, ""},
		{"unplanned epic", nil, "epic: " + epicRef + "\n", "no approved plan", 0, ""},
		{"epic awaiting review", func() error {
			_, err := IndexPlan(context.Background(), epic, "")
			return err
		}, "epic: " + epicRef + "\n", "no approved plan", 0, ""},
		{"inside approved epic inherits", func() error {
			_, err := Approve(context.Background(), epic, "")
			return err
		}, "epic: " + epicRef + "\nconcepts: [auth]\nnew_concepts: [billing]\ncontracts_changed: [api]\n", "", 0, epicRef},
		{"outside the envelope tiers normally", nil, "epic: " + epicRef + "\nconcepts: [auth]\ncontracts_changed: [schema]\n", "", 2, ""},
		{"own decisions tier normally", nil, "epic: " + epicRef + "\nconcepts: [auth]\ndecisions: [{q: which}]\n", "", 1, ""},
		{"sensitive path does not inherit", nil, "epic: " + epicRef + "\nconcepts: [auth]\npaths: [internal/auth/**]\n", "", 2, ""},
		{"epic that is itself a child", func() error {
			// Nesting from before the one-level rule: the epic has a parent.
			_, err := db.Exec(`UPDATE tickets SET parent_id = ? WHERE id = ?`, add(), epic)
			return err
		}, "epic: " + epicRef + "\nconcepts: [auth]\n", "one level deep", 0, ""},
		{"epic whose plan names an epic", func() error {
			if _, err := db.Exec(`UPDATE tickets SET parent_id = NULL WHERE id = ?`, epic); err != nil {
				return err
			}
			_, err := db.Exec(`UPDATE tickets SET plan = json_set(plan, '$.epic', 'fe-1') WHERE id = ?`, epic)
			return err
		}, "epic: " + epicRef + "\nconcepts: [auth]\n", "one level deep", 0, ""},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			if step.setup != nil {
				if err := step.setup(); err != nil {
					t.Fatalf("setup: %v", err)
				}
			}
			ref := FormatID("fe", child, nil)
			plan := "---\nticket: " + ref + "\n" + step.front + "acceptance: [it works]\n---\n"
			if err := os.WriteFile(filepath.Join(repo, "plans", ref+".md"), []byte(plan), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := IndexPlan(context.Background(), child, "")
			if step.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), step.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, step.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("IndexPlan: %v", err)
			}
			if got.Review.Tier != step.wantTier || got.Review.InheritedFrom != step.wantInherited {
				t.Fatalf("Review = %#v, want tier %d inherited from %q", got.Review, step.wantTier, step.wantInherited)
			}
			in, err := os.ReadFile(hook + ".in")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(in), `"epic":{`) || !strings.Contains(string(in), `"contracts_changed":["api"]`) {
				t.Fatalf("hook stdin = %s, want the epic's frontmatter", in)
			}
			var event string
			if err := db.QueryRow(`SELECT data FROM ticket_events WHERE ticket_id = ? AND event = 'plan' ORDER BY id DESC LIMIT 1`, child).Scan(&event); err != nil {
				t.Fatal(err)
			}
			if step.wantInherited != "" && !strings.Contains(event, `"inherited_from":"`+step.wantInherited+`"`) {
				t.Fatalf("plan event = %s, want inherited_from %s", event, step.wantInherited)
			}
			if !strings.Contains(event, `"hash":"`+got.Review.Hash+`"`) {
				t.Fatalf("plan event = %s, want the content hash", event)
			}
			if step.wantTier == 2 && !strings.Contains(event, `"triggers":[{"code":`) {
				t.Fatalf("plan event = %s, want triggers", event)
			}
		})
	}
}

func TestPlanLeases(t *testing.T) {
	setupTestDB(t)
	t.Setenv("HOME", t.TempDir())
	repos := map[string]string{"frontend": t.TempDir(), "backend": t.TempDir()}
	keys := map[string]string{"frontend": "fe", "backend": "be"}
	for name, repo := range repos {
		if _, err := CreateProject(Project{Name: name, Key: keys[name], RepoPath: repo}); err != nil {
			t.Fatalf("CreateProject: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(repo, "plans"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	add := func(project, front string) string {
		id64, err := Add("lease me", "", 1, project, nil)
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		id := id64
		ref := FormatID(keys[project], id, nil)
		plan := "---\nticket: " + ref + "\n" + front + "---\n"
		if err := os.WriteFile(filepath.Join(repos[project], "plans", ref+".md"), []byte(plan), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE tickets SET status = 'in_progress' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	holder := add("frontend", "concepts: [auth]\n")
	rival := add("frontend", "new_concepts: [auth, billing]\n")
	other := add("backend", "concepts: [auth]\n")

	// Steps run in order; setup is SQL run against the holder first.
	steps := []struct {
		name    string
		setup   string
		id      string
		wantErr string
	}{
		{"holder acquires", "", holder, ""},
		{"holder replans its own lease", "", holder, ""},
		{"overlap is refused", "", rival, holder},
		{"other project is independent", "", other, ""},
		{"reopening releases", `UPDATE tickets SET status = 'open' WHERE id = ?`, rival, ""},
		{"rival now holds it", `UPDATE tickets SET status = 'in_progress' WHERE id = ?`, holder, rival},
		{"done releases", `UPDATE tickets SET status = 'done' WHERE id = ?`, rival, ""},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			if step.setup != "" {
				if _, err := db.Exec(step.setup, holder); err != nil {
					t.Fatal(err)
				}
			}
			_, err := IndexPlan(context.Background(), step.id, "")
			if step.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if step.wantErr == "" {
				return
			}
			want, refErr := RefFor("frontend", step.wantErr)
			if refErr != nil {
				t.Fatalf("RefFor: %v", refErr)
			}
			if err == nil || !strings.Contains(err.Error(), want+" ") || !strings.Contains(err.Error(), `"frontend"`) {
				t.Fatalf("error = %v, want naming %s in project frontend", err, want)
			}
		})
	}

	leases, err := Leases("frontend")
	if err != nil {
		t.Fatalf("Leases: %v", err)
	}
	want := []Lease{{"frontend", "auth", rival}, {"frontend", "billing", rival}}
	if !reflect.DeepEqual(leases, want) {
		t.Fatalf("Leases() = %v, want %v", leases, want)
	}
	// A reopened ticket keeps its cached plan; claim-next must pass it over
	// while another ticket leases its concepts, then claim it once released.
	if _, err := db.Exec(`UPDATE tickets SET status = 'open' WHERE id = ?`, holder); err != nil {
		t.Fatal(err)
	}
	plain64, err := Add("no plan", "", 2, "frontend", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	for _, claim := range []struct {
		name  string
		setup string // SQL run against the rival first
		want  string
	}{
		{"skips overlapping plan", "", plain64},
		{"claims once released", `UPDATE tickets SET status = 'done' WHERE id = ?`, holder},
	} {
		t.Run(claim.name, func(t *testing.T) {
			if claim.setup != "" {
				if _, err := db.Exec(claim.setup, rival); err != nil {
					t.Fatal(err)
				}
			}
			got, err := ClaimNext("frontend")
			if err != nil || got.ID != claim.want {
				t.Fatalf("ClaimNext() = %s, %v; want %s", got.ID, err, claim.want)
			}
		})
	}
	if _, err := db.Exec(`UPDATE tickets SET status = 'in_progress' WHERE id = ?`, rival); err != nil {
		t.Fatal(err)
	}

	stale, err := StaleTickets(StaleOptions{Project: "frontend"})
	if err != nil {
		t.Fatalf("StaleTickets: %v", err)
	}
	for _, ticket := range stale {
		if ticket.ID == rival && !reflect.DeepEqual(ticket.Leases, []string{"auth", "billing"}) {
			t.Fatalf("stale rival Leases = %v", ticket.Leases)
		}
	}
}

func TestPlanConceptRegistry(t *testing.T) {
	setupTestDB(t)
	t.Setenv("HOME", t.TempDir())
	repo := t.TempDir()
	if _, err := CreateProject(Project{Name: "frontend", Key: "fe", RepoPath: repo}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	id64, err := Add("plan me", "", 1, "frontend", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	id := id64
	ref := FormatID("fe", id, nil)
	planPath := filepath.Join(repo, "plan.md")
	index := func(front string) error {
		if err := os.WriteFile(planPath, []byte("---\nticket: "+ref+"\n"+front+"---\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := IndexPlan(context.Background(), id, planPath)
		return err
	}

	if err := index("concepts: [anything]\n"); err != nil {
		t.Fatalf("without a registry, IndexPlan() = %v, want skipped validation", err)
	}
	if _, err := Concepts("frontend"); !errors.Is(err, ErrNoRegistry) {
		t.Fatalf("Concepts() without registry = %v, want ErrNoRegistry", err)
	}

	registry := "auth:\n  owner: team-a\n  module: internal/auth\nbilling:\n"
	if err := os.WriteFile(filepath.Join(repo, conceptsFile), []byte(registry), 0o644); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		front   string
		wantErr string
	}{
		{"registered", "concepts: [auth, billing]\n", ""},
		{"unregistered", "concepts: [auth, authn]\n", "concepts not in concepts.yaml: authn"},
		{"declared new", "concepts: [auth]\nnew_concepts: [authn]\n", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := index(tc.front)
			if tc.wantErr == "" && err != nil {
				t.Fatalf("IndexPlan(): %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("IndexPlan() error = %v, want containing %q", err, tc.wantErr)
			}
		})
	}

	if _, err := db.Exec(`UPDATE tickets SET status = 'in_progress' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	got, err := Concepts("frontend")
	if err != nil {
		t.Fatalf("Concepts: %v", err)
	}
	want := []Concept{
		{Name: "auth", Owner: "team-a", Module: "internal/auth", LeasedBy: []string{id}},
		{Name: "billing"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Concepts() = %+v, want %+v", got, want)
	}
}

func TestInitRegistry(t *testing.T) {
	dir := t.TempDir()
	path, err := InitRegistry(dir)
	if err != nil {
		t.Fatalf("InitRegistry: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if concepts, err := parseConcepts(data); err != nil || len(concepts) != 0 {
		t.Fatalf("parseConcepts(template) = %v, %v; want empty", concepts, err)
	}
	if _, err := InitRegistry(dir); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second InitRegistry() = %v, want already exists", err)
	}
}

func TestListByConcept(t *testing.T) {
	setupTestDB(t)
	if _, err := CreateProject(Project{Name: "acme"}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	add := func(plan string) string {
		id, err := Add("concept ticket", "", 1, "acme", nil)
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		if plan != "" {
			if _, err := db.Exec(`UPDATE tickets SET plan = ? WHERE id = ?`, plan, id); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	auth := add(`{"concepts":["auth.session"],"new_concepts":["auth.token"]}`)
	billing := add(`{"concepts":["billing"]}`)
	add("")

	cases := []struct {
		name     string
		concepts []string
		want     map[string][]string
	}{
		{"concepts", []string{"auth.session"}, map[string][]string{auth: {"auth.session", "auth.token"}}},
		{"new_concepts", []string{"auth.token"}, map[string][]string{auth: {"auth.session", "auth.token"}}},
		{"any of several", []string{"billing", "auth.session"}, map[string][]string{auth: {"auth.session", "auth.token"}, billing: {"billing"}}},
		{"unknown", []string{"nope"}, map[string][]string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tickets, err := ListTickets(ListOptions{Project: "acme", Concepts: tc.concepts})
			if err != nil {
				t.Fatalf("ListTickets: %v", err)
			}
			got := map[string][]string{}
			for _, ticket := range tickets {
				got[ticket.ID] = ticket.Concepts
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// A plan written under an earlier name of the ticket is found again: the
// legacy number of a migrated ticket, or a shorter hex prefix.
func TestDefaultPlanPathFindsEarlierNames(t *testing.T) {
	setupTestDB(t)
	repo := t.TempDir()
	if _, err := CreateProject(Project{Name: "frontend", Key: "fe", RepoPath: repo}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	id, err := Add("plan me", "", 1, "frontend", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := db.Exec(`UPDATE tickets SET legacy_id = 852 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	ticket, err := Show(id)
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	current, err := RefFor("frontend", id)
	if err != nil {
		t.Fatalf("RefFor: %v", err)
	}
	plans := filepath.Join(repo, "plans")
	tests := []struct {
		name  string
		files []string
		want  string
	}{
		{"no plan yet uses the current short form", nil, current + ".md"},
		{"legacy number", []string{"fe-852.md"}, "fe-852.md"},
		{"hex prefix", []string{"fe-" + id[:4] + ".md"}, "fe-" + id[:4] + ".md"},
		{"another ticket's number is not a match", []string{"fe-853.md"}, current + ".md"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.RemoveAll(plans); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(plans, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, f := range tt.files {
				if err := os.WriteFile(filepath.Join(plans, f), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got, err := DefaultPlanPath(ticket)
			if err != nil {
				t.Fatalf("DefaultPlanPath: %v", err)
			}
			if want := filepath.Join(plans, tt.want); got != want {
				t.Errorf("DefaultPlanPath = %q, want %q", got, want)
			}
		})
	}
}

// approvedPlan creates a tier 1 ticket with one dependency and approves its
// plan, returning the ids and the plan file's path and content.
func approvedPlan(t *testing.T) (id, dependency, path, content string) {
	t.Helper()
	setupTestDB(t)
	t.Setenv("HOME", t.TempDir())
	repo := t.TempDir()
	if _, err := CreateProject(Project{Name: "frontend", Key: "fe", RepoPath: repo}); err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	dependency, err := Add("first", "", 1, "frontend", nil)
	if err != nil {
		t.Fatalf("Add dependency: %v", err)
	}
	id, err = Add("plan me", "the body", 1, "frontend", nil)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := Edit(id, EditOptions{DependsOnIDs: &[]string{dependency}}); err != nil {
		t.Fatalf("Edit: %v", err)
	}
	for _, dir := range []string{"plans", ".tix"} {
		if err := os.MkdirAll(filepath.Join(repo, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	hook := "#!/bin/sh\ncat >/dev/null\necho '{\"tier\":1}'\n"
	if err := os.WriteFile(filepath.Join(repo, ".tix", "plan-hook"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	ref := FormatID("fe", id, nil)
	path = filepath.Join(repo, "plans", ref+".md")
	content = "---\nticket: " + ref + "\nconcepts: [auth]\npaths: [cmd/*.go]\ncontracts_changed: [api]\n" +
		"acceptance: [it works]\ntests: [a_test.go]\ndecisions: []\n---\nbody text\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := IndexPlan(context.Background(), id, path); err != nil {
		t.Fatalf("IndexPlan: %v", err)
	}
	if _, err := Approve(context.Background(), id, "tester"); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	return id, dependency, path, content
}

func reviewState(t *testing.T, id string) string {
	t.Helper()
	plan, err := planFor(id)
	if err != nil {
		t.Fatalf("planFor: %v", err)
	}
	return plan.Review.State
}

func TestApprovalBoundToPlanFile(t *testing.T) {
	tests := []struct {
		name     string
		old, new string
		want     string
	}{
		{"unchanged", "", "", ReviewApproved},
		{"CRLF line endings", "\n", "\r\n", ReviewApproved},
		{"trailing whitespace", "body text\n", "body text  \t\n\n\n", ReviewApproved},
		{"acceptance", "it works", "it mostly works", ReviewAwaiting},
		{"tests", "a_test.go", "b_test.go", ReviewAwaiting},
		{"decisions", "decisions: []", "decisions: [{q: which}]", ReviewAwaiting},
		{"contracts", "[api]", "[api, schema]", ReviewAwaiting},
		{"wider paths", "[cmd/*.go]", "[cmd/*.go, internal/**]", ReviewAwaiting},
		{"narrower paths", "[cmd/*.go]", "[cmd/plan.go]", ReviewAwaiting},
		{"concepts", "[auth]", "[billing]", ReviewAwaiting},
		{"unknown key", "decisions: []", "decisions: []\nnote: x", ReviewAwaiting},
		{"body text", "body text", "other text", ReviewAwaiting},
		{"leading whitespace", "body text", "  body text", ReviewAwaiting},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id, _, path, content := approvedPlan(t)
			if err := os.WriteFile(path, []byte(strings.ReplaceAll(content, tc.old, tc.new)), 0o644); err != nil {
				t.Fatal(err)
			}
			plan, err := IndexPlan(context.Background(), id, path)
			if err != nil {
				t.Fatalf("IndexPlan: %v", err)
			}
			if plan.Review.State != tc.want {
				t.Fatalf("state = %q, want %q", plan.Review.State, tc.want)
			}
			if kept := plan.Review.Actor == "tester"; kept != (tc.want == ReviewApproved) {
				t.Errorf("actor = %q with state %q", plan.Review.Actor, plan.Review.State)
			}
		})
	}
}

func TestApprovalBoundToTicket(t *testing.T) {
	text := func(s string) *string { return &s }
	priority := 4
	tests := []struct {
		name   string
		change func(id, dependency string) error
		want   string
	}{
		{"title", func(id, _ string) error { _, err := Edit(id, EditOptions{Title: text("new")}); return err }, ReviewAwaiting},
		{"body", func(id, _ string) error { _, err := Edit(id, EditOptions{Body: text("new")}); return err }, ReviewAwaiting},
		{"parent", func(id, dep string) error { _, err := Edit(id, EditOptions{ParentID: &dep}); return err }, ReviewAwaiting},
		{"cleared dependencies", func(id, _ string) error { _, err := Edit(id, EditOptions{ClearDependencies: true}); return err }, ReviewAwaiting},
		{"removed dependency ticket", func(_, dep string) error { return Remove(dep, "frontend") }, ReviewAwaiting},
		{"same title", func(id, _ string) error { _, err := Edit(id, EditOptions{Title: text("plan me")}); return err }, ReviewApproved},
		{"priority", func(id, _ string) error { _, err := Edit(id, EditOptions{Priority: &priority}); return err }, ReviewApproved},
		{"status", func(id, _ string) error { _, err := Edit(id, EditOptions{Status: text("deferred")}); return err }, ReviewApproved},
		{"order", func(id, dependency string) error { return Reorder([]string{id, dependency}) }, ReviewApproved},
		{"note", func(id, _ string) error { return Note(id, "a note") }, ReviewApproved},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id, dependency, path, _ := approvedPlan(t)
			if err := tc.change(id, dependency); err != nil {
				t.Fatalf("change: %v", err)
			}
			if got := reviewState(t, id); got != tc.want {
				t.Fatalf("state after change = %q, want %q", got, tc.want)
			}
			plan, err := IndexPlan(context.Background(), id, path)
			if err != nil {
				t.Fatalf("IndexPlan: %v", err)
			}
			if plan.Review.State != tc.want {
				t.Errorf("state after re-plan = %q, want %q", plan.Review.State, tc.want)
			}
		})
	}
}

func TestApproveRefusesChangedContent(t *testing.T) {
	tests := []struct {
		name   string
		change func(id, path, content string) error
	}{
		{"plan file", func(_, path, content string) error { return os.WriteFile(path, []byte(content+"more\n"), 0o644) }},
		{"ticket body", func(id, _, _ string) error {
			body := "new"
			_, err := Edit(id, EditOptions{Body: &body})
			return err
		}},
		{"missing plan file", func(_, path, _ string) error { return os.Remove(path) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id, _, path, content := approvedPlan(t)
			// Put the plan back in the queue with the hash it was indexed with.
			if _, err := db.Exec(`UPDATE tickets SET plan = json_set(plan, '$.review.state', ?) WHERE id = ?`, ReviewAwaiting, id); err != nil {
				t.Fatal(err)
			}
			if err := tc.change(id, path, content); err != nil {
				t.Fatalf("change: %v", err)
			}
			if _, err := Approve(context.Background(), id, ""); err == nil {
				t.Fatal("Approve() succeeded, want an error")
			}
			if got := reviewState(t, id); got != ReviewAwaiting {
				t.Errorf("state = %q, want %q", got, ReviewAwaiting)
			}
		})
	}
}

func TestApproveEventRecordsActorAndHash(t *testing.T) {
	id, _, _, _ := approvedPlan(t)
	plan, err := planFor(id)
	if err != nil {
		t.Fatalf("planFor: %v", err)
	}
	events, err := Events(id)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	var data struct {
		Hash       string `json:"hash"`
		ApprovedBy string `json:"approved_by"`
		Actor      string `json:"actor"`
	}
	for _, event := range events {
		if event.Event == "approve" {
			if err := json.Unmarshal(event.Data, &data); err != nil {
				t.Fatalf("decoding approve event: %v", err)
			}
		}
	}
	if len(data.Hash) != 64 || data.Hash != plan.Review.Hash || data.ApprovedBy == "" || data.Actor != "tester" {
		t.Errorf("approve event = %+v, want the review's hash %q, an OS user and actor tester", data, plan.Review.Hash)
	}
	if _, err := time.Parse(time.RFC3339, plan.Review.ApprovedAt); err != nil {
		t.Errorf("approved_at = %q: %v", plan.Review.ApprovedAt, err)
	}
}

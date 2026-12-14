package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/waygatetech/tix/internal/tix"
)

// sizedBody builds a body with the given Scope and Acceptance item counts and
// an Estimate line.
func sizedBody(scopeItems, acceptanceItems int, estimate string) string {
	return "## Scope\n" + strings.Repeat("- item\n", scopeItems) +
		"\n## Acceptance criteria\n" + strings.Repeat("- [ ] item\n", acceptanceItems) +
		"\n## Estimate\n" + estimate + "\n"
}

func TestAddRejectsOversizedTicket(t *testing.T) {
	tests := []struct {
		name         string
		body         string
		wantRule     string
		wantSection  string
		wantObserved string
		wantLimit    string
	}{
		{name: "estimate over limit", body: sizedBody(2, 2, "900 lines."), wantRule: "estimate-over-limit", wantSection: "estimate", wantObserved: "900", wantLimit: "max 500"},
		{name: "scope too long", body: sizedBody(8, 2, "100 lines."), wantRule: "scope-too-long", wantSection: "scope", wantObserved: "8", wantLimit: "max 6"},
		{name: "acceptance too long", body: sizedBody(2, 9, "100 lines."), wantRule: "scope-too-long", wantSection: "acceptance_criteria", wantObserved: "9", wantLimit: "max 6"},
		{name: "schema and ui mixed", body: "## Scope\n- Add a migration\n- Build a screen\n\n## Estimate\n50 lines.\n", wantRule: "schema-ui-mix", wantSection: "scope", wantObserved: `schema term "migration" and UI term "screen"`, wantLimit: "one layer per ticket"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setupTestDB(t)
			res, _, err := addTool(context.Background(), nil, addArgs{Title: "big", Body: tc.body, Project: "acme", Create: true})
			if err != nil {
				t.Fatalf("addTool returned a transport error, want an error result: %v", err)
			}
			if !res.IsError {
				t.Fatalf("result = %q, want IsError", resultText(t, res))
			}
			var got tix.SizingError
			if err := json.Unmarshal([]byte(resultText(t, res)), &got); err != nil {
				t.Fatalf("result is not the JSON payload: %v", err)
			}
			if len(got.Violations) != 1 {
				t.Fatalf("violations = %+v, want exactly one", got.Violations)
			}
			v := got.Violations[0]
			if v.Rule != tc.wantRule || v.Section != tc.wantSection || v.Observed != tc.wantObserved || v.Limit != tc.wantLimit || v.Suggestion == "" {
				t.Errorf("violation = %+v, want rule %q section %q observed %q limit %q and a suggestion", v, tc.wantRule, tc.wantSection, tc.wantObserved, tc.wantLimit)
			}
			// A rejected ticket must not create the project on the way.
			projects, err := tix.Projects()
			if err != nil {
				t.Fatalf("Projects: %v", err)
			}
			if len(projects) != 0 {
				t.Errorf("projects = %v, want none", projects)
			}
		})
	}
}

func TestAddAcceptsTicketThatFits(t *testing.T) {
	setupTestDB(t)
	res, _, err := addTool(context.Background(), nil, addArgs{Title: "small", Body: sizedBody(6, 6, "500 lines."), Project: "acme", Create: true})
	if err != nil {
		t.Fatalf("addTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("result = %q, want a created ticket", resultText(t, res))
	}
}

func TestAddBatchRejectsOversizedTicketsWhole(t *testing.T) {
	setupTestDB(t)
	fits := sizedBody(2, 2, "50 lines.")
	res, _, err := addBatchTool(context.Background(), nil, addBatchArgs{
		Project: "acme",
		Create:  true,
		Tickets: []batchTicket{
			{Title: "fits", Body: fits},
			{Title: "too many items", Body: sizedBody(8, 2, "50 lines.")},
			{Title: "also fits", Body: fits, DependsOnIndexes: []int{0}},
			{Title: "too many lines and layers", Body: "## Scope\n- Add an endpoint\n- Build a page\n\n## Estimate\n1,000 lines.\n"},
		},
	})
	if err != nil {
		t.Fatalf("addBatchTool returned a transport error, want an error result: %v", err)
	}
	if !res.IsError {
		t.Fatalf("result = %q, want IsError", resultText(t, res))
	}
	var got tix.BatchSizingError
	if err := json.Unmarshal([]byte(resultText(t, res)), &got); err != nil {
		t.Fatalf("result is not the JSON payload: %v", err)
	}

	want := []struct {
		index int
		rules []string
	}{
		{1, []string{"scope-too-long"}},
		{3, []string{"estimate-over-limit", "schema-ui-mix"}},
	}
	if len(got.Tickets) != len(want) {
		t.Fatalf("rejected tickets = %+v, want indexes 1 and 3", got.Tickets)
	}
	for i, w := range want {
		ticket := got.Tickets[i]
		var rules []string
		for _, v := range ticket.Violations {
			rules = append(rules, v.Rule)
			if v.Section == "" || v.Observed == "" || v.Limit == "" || v.Suggestion == "" {
				t.Errorf("tickets[%d] violation %+v is missing a field", ticket.Index, v)
			}
		}
		if ticket.Index != w.index || strings.Join(rules, ",") != strings.Join(w.rules, ",") {
			t.Errorf("rejected ticket = index %d rules %v, want index %d rules %v", ticket.Index, rules, w.index, w.rules)
		}
	}

	// Nothing is written, not even the tickets that fit or the project.
	projects, err := tix.Projects()
	if err != nil {
		t.Fatalf("Projects: %v", err)
	}
	if len(projects) != 0 {
		t.Errorf("projects = %v, want none after a rejected batch", projects)
	}
}

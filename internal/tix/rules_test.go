package tix

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// The embedded sizing rubric is the source of truth for the limits the draft
// checks enforce, so it must name every one of them.
func TestSizingRubricMatchesChecks(t *testing.T) {
	rubric := SizingRubric()
	tests := []struct {
		name string
		want string
	}{
		{"estimate limit", fmt.Sprintf("N <= %d", maxEstimateLines)},
		{"scope item limit", fmt.Sprintf("has <= %d items", maxSectionItems)},
		{"schema terms", "`migration`, `schema`, `endpoint`, `api`"},
		{"ui terms", "`screen`, `page`, `view`, `component`"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !strings.Contains(rubric, tt.want) {
				t.Errorf("sizing rubric does not contain %q", tt.want)
			}
		})
	}
	for _, id := range append([]string{"estimate-missing"}, sizingRuleIDs...) {
		if !strings.Contains(rubric, "`"+id+"`") {
			t.Errorf("sizing rubric does not mention rule %q", id)
		}
	}
}

// sizingRuleIDs are the rules CheckSizing enforces.
var sizingRuleIDs = []string{"estimate-over-limit", "scope-too-long", "schema-ui-mix"}

func TestSizingSummary(t *testing.T) {
	summary := SizingSummary()
	tests := []struct {
		name string
		want string
	}{
		{"states the rules are checked", "tix checks each draft"},
		{"draft rule", "- estimate-over-limit: Estimate is within the line budget"},
		{"split piece rule", "- piece-deps-forward-only: Dependencies point backward"},
		{"split instruction", "If a ticket would break any rule, split it before calling this tool."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !strings.Contains(summary, tt.want) {
				t.Errorf("SizingSummary() = %q, want it to contain %q", summary, tt.want)
			}
		})
	}
	if strings.Contains(summary, "|") {
		t.Errorf("SizingSummary() leaked table markup: %q", summary)
	}
}

// sizingErr returns a func yielding the first sizing violation body earns as a
// RuleError citing the registered rule, or nil.
func sizingErr(body string) func() error {
	return func() error {
		v := sizingViolations(body)
		if len(v) == 0 {
			return nil
		}
		return violation(v[0].Rule, "%s", v[0].String())
	}
}

// Every validator check must cite exactly one registered rule, and every
// registered rule must be raised by some check.
func TestRulesCoverValidatorChecks(t *testing.T) {
	ids := map[string]bool{}
	for _, rule := range Rules() {
		if ids[rule.ID] {
			t.Fatalf("duplicate rule id %q", rule.ID)
		}
		if rule.Severity != "error" && rule.Severity != "warning" {
			t.Fatalf("rule %q has severity %q", rule.ID, rule.Severity)
		}
		ids[rule.ID] = true
	}

	tests := []struct {
		name string
		err  func() error
		want string
	}{
		{name: "empty title", err: func() error { return CheckDraft("", "b") }, want: "title-required"},
		{name: "empty body", err: func() error { return CheckDraft("t", "") }, want: "body-required"},
		{name: "priority too high", err: func() error { _, err := NewTicket("t", "b", 6, "p", nil); return err }, want: "priority-range"},
		{name: "priority negative", err: func() error { _, err := NewTicket("t", "b", -1, "p", nil); return err }, want: "priority-range"},
		{name: "missing estimate", err: func() error { return CheckDraftWarnings("t", "b")[0] }, want: "estimate-missing"},
		{name: "oversized estimate", err: sizingErr("## Estimate\n700 lines.\n"), want: "estimate-over-limit"},
		{name: "overlong scope", err: sizingErr("## Estimate\n10 lines.\n## Scope\n" + strings.Repeat("- x\n", 7)), want: "scope-too-long"},
		{name: "schema and ui scope", err: sizingErr("## Estimate\n10 lines.\n## Scope\n- Add a migration\n- Build a screen\n"), want: "schema-ui-mix"},
	}
	raised := map[string]bool{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var ruleErr *RuleError
			if err := tt.err(); !errors.As(err, &ruleErr) {
				t.Fatalf("got %v, want a RuleError", err)
			}
			if ruleErr.Rule.ID != tt.want || !ids[ruleErr.Rule.ID] {
				t.Fatalf("got rule %q, want registered %q", ruleErr.Rule.ID, tt.want)
			}
			if !strings.Contains(ruleErr.Error(), "["+tt.want+"]") {
				t.Fatalf("message %q lacks rule id", ruleErr.Error())
			}
			raised[tt.want] = true
		})
	}
	for id := range ids {
		if !raised[id] {
			t.Errorf("rule %q is registered but no check raises it", id)
		}
	}
}

func TestCheckDraftAcceptsValidDraft(t *testing.T) {
	if err := CheckDraft("t", "b"); err != nil {
		t.Fatal(err)
	}
}

func TestTicketTemplateHeadings(t *testing.T) {
	for _, heading := range []string{"## Context", "## Scope", "## Out of scope", "## Acceptance criteria", "## Estimate", "## Relevant rules"} {
		if !strings.Contains(TicketTemplate, heading) {
			t.Errorf("template lacks %q", heading)
		}
	}
}

func TestRunDraftChecksCollectsWarnings(t *testing.T) {
	warnRule := Rule{ID: "test-warning", Field: "body", Description: "d", Severity: "warning"}
	warnLong := func(title, body string) *RuleError {
		if len(body) > 3 {
			return &RuleError{Rule: warnRule, Msg: "body is long"}
		}
		return nil
	}
	warnTitle := func(title, body string) *RuleError {
		if title == "x" {
			return &RuleError{Rule: warnRule, Msg: "title is x"}
		}
		return nil
	}

	tests := []struct {
		name   string
		checks []DraftCheck
		title  string
		body   string
		want   []string
	}{
		{name: "no checks", title: "t", body: "b", want: nil},
		{name: "passing draft", checks: []DraftCheck{warnLong, warnTitle}, title: "t", body: "b", want: nil},
		{name: "one warning", checks: []DraftCheck{warnLong, warnTitle}, title: "t", body: "long body", want: []string{"body is long [test-warning]"}},
		{name: "two warnings in order", checks: []DraftCheck{warnLong, warnTitle}, title: "x", body: "long body", want: []string{"body is long [test-warning]", "title is x [test-warning]"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, w := range runDraftChecks(tc.checks, tc.title, tc.body) {
				got = append(got, w.Error())
			}
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("warnings = %q, want %q", got, tc.want)
			}
		})
	}
}

// bodyWith builds a ticket body with the given Estimate text and item counts
// for the Scope and Acceptance criteria sections. A nil estimate omits the
// Estimate section.
func bodyWith(estimate *string, scopeItems, acceptanceItems int) string {
	items := func(n int, prefix string) string {
		return strings.Repeat(prefix+"item\n", n)
	}
	body := "## Context\nwhy\n\n## Scope\n" + items(scopeItems, "- ") + "\n## Out of scope\n- nothing\n\n## Acceptance criteria\n" + items(acceptanceItems, "- [ ] ")
	if estimate != nil {
		body += "\n## Estimate\n" + *estimate + "\n"
	}
	return body + "\n## Relevant rules\nNone.\n"
}

func TestCheckSizing(t *testing.T) {
	str := func(s string) *string { return &s }
	tests := []struct {
		name string
		body string
		want []string
	}{
		{name: "compliant body", body: bodyWith(str("~150 lines including tests."), 3, 3), want: nil},
		{name: "missing estimate is a warning, not a rejection", body: bodyWith(nil, 3, 3), want: nil},
		{name: "700 line estimate", body: bodyWith(str("~700 lines including tests."), 3, 3), want: []string{"estimate-over-limit"}},
		{name: "estimate with comma", body: bodyWith(str("1,200 changed lines."), 3, 3), want: []string{"estimate-over-limit"}},
		{name: "estimate at limit", body: bodyWith(str("500 lines."), 3, 3), want: nil},
		{name: "unparseable estimate", body: bodyWith(str("a fair amount"), 3, 3), want: nil},
		{name: "scope at limit", body: bodyWith(str("100 lines."), 6, 6), want: nil},
		{name: "scope too long", body: bodyWith(str("100 lines."), 7, 3), want: []string{"scope-too-long"}},
		{name: "acceptance too long", body: bodyWith(str("100 lines."), 3, 7), want: []string{"scope-too-long"}},
		{name: "all three at once", body: bodyWith(nil, 7, 3) + "\n## Estimate\n900 lines.\n", want: []string{"estimate-over-limit", "scope-too-long"}},
		{name: "heading case ignored", body: "## estimate\n50 lines.\n", want: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, v := range sizingViolations(tc.body) {
				got = append(got, v.Rule)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("violations = %v, want %v", got, tc.want)
			}
			if err := CheckSizing(tc.body); (err != nil) != (len(tc.want) > 0) {
				t.Fatalf("CheckSizing error = %v, want error: %v", err, len(tc.want) > 0)
			}
		})
	}
}

// Each violation must carry every field a caller needs to fix the draft.
func TestSizingViolationDetails(t *testing.T) {
	str := func(s string) *string { return &s }
	tests := []struct {
		name         string
		body         string
		rule         string
		section      string
		observed     string
		limit        string
		suggestionIn string
	}{
		{name: "estimate over limit", body: bodyWith(str("1,200 changed lines."), 3, 3), rule: "estimate-over-limit", section: "estimate", observed: "1200", limit: "max 500", suggestionIn: "at least 3 tickets"},
		{name: "scope too long", body: bodyWith(str("100 lines."), 7, 3), rule: "scope-too-long", section: "scope", observed: "7", limit: "max 6", suggestionIn: "at least 2 tickets"},
		{name: "acceptance too long", body: bodyWith(str("100 lines."), 3, 13), rule: "scope-too-long", section: "acceptance_criteria", observed: "13", limit: "max 6", suggestionIn: "at least 3 tickets"},
		{name: "schema and ui", body: "## Scope\n- Add a migration\n- Build a Screen\n\n## Estimate\n50 lines.\n", rule: "schema-ui-mix", section: "scope", observed: `schema term "migration" and UI term "screen"`, limit: "one layer per ticket", suggestionIn: "--depends-on"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var err error = CheckSizing(tc.body)
			var sizing *SizingError
			if !errors.As(err, &sizing) || len(sizing.Violations) != 1 {
				t.Fatalf("got %v, want one violation", err)
			}
			v := sizing.Violations[0]
			if v.Rule != tc.rule || v.Section != tc.section || v.Observed != tc.observed || v.Limit != tc.limit {
				t.Errorf("violation = %+v, want rule %q section %q observed %q limit %q", v, tc.rule, tc.section, tc.observed, tc.limit)
			}
			if !strings.Contains(v.Suggestion, tc.suggestionIn) || strings.Contains(v.Suggestion, "\n") {
				t.Errorf("suggestion %q should be one line containing %q", v.Suggestion, tc.suggestionIn)
			}
			payload, err := sizing.JSON()
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{`"rule"`, `"section"`, `"observed"`, `"limit"`, `"suggestion"`} {
				if !strings.Contains(payload, key) {
					t.Errorf("JSON %s lacks %s", payload, key)
				}
			}
		})
	}
}

func TestCheckBatchSizing(t *testing.T) {
	est := "50 lines."
	ok := bodyWith(&est, 3, 3)
	big := bodyWith(&est, 9, 3)
	tests := []struct {
		name      string
		bodies    []string
		wantIndex []int
	}{
		{name: "all fit", bodies: []string{ok, ok}, wantIndex: nil},
		{name: "one fails", bodies: []string{ok, big, ok}, wantIndex: []int{1}},
		{name: "every failure is listed", bodies: []string{big, ok, bodyWith(&est, 3, 9)}, wantIndex: []int{0, 2}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			titles := make([]string, len(tc.bodies))
			for i := range titles {
				titles[i] = fmt.Sprintf("t%d", i)
			}
			err := CheckBatchSizing(titles, tc.bodies)
			var batch *BatchSizingError
			if tc.wantIndex == nil {
				if err != nil {
					t.Fatalf("got %v, want nil", err)
				}
				return
			}
			if !errors.As(err, &batch) {
				t.Fatalf("got %v, want a BatchSizingError", err)
			}
			var got []int
			for _, ticket := range batch.Tickets {
				got = append(got, ticket.Index)
				if ticket.Title != titles[ticket.Index] || len(ticket.Violations) == 0 {
					t.Errorf("ticket entry %+v is missing its title or violations", ticket)
				}
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.wantIndex) {
				t.Fatalf("failing indexes = %v, want %v", got, tc.wantIndex)
			}
		})
	}
}

func TestCheckSchemaUIMix(t *testing.T) {
	body := func(context, scope, outOfScope string) string {
		return "## Context\n" + context + "\n\n## Scope\n" + scope + "\n\n## Out of scope\n" + outOfScope + "\n\n## Estimate\n50 lines.\n"
	}
	tests := []struct {
		name string
		body string
		want bool
	}{
		{name: "schema and screen", body: body("why", "- Add a migration\n- Build a settings screen", "- nothing"), want: true},
		{name: "api and component, mixed case", body: body("why", "- New API endpoint\n- A Component for it", "- nothing"), want: true},
		{name: "plural terms", body: body("why", "- Change schemas\n- Update pages", "- nothing"), want: true},
		{name: "schema only", body: body("why", "- Add a migration\n- New endpoint", "- nothing"), want: false},
		{name: "ui only", body: body("why", "- Build a screen\n- New page component", "- nothing"), want: false},
		{name: "neither", body: body("why", "- Refactor the parser", "- nothing"), want: false},
		{name: "ui term only in context", body: body("the page is slow", "- Add a migration", "- nothing"), want: false},
		{name: "ui term only in out of scope", body: body("why", "- Add a migration", "- Any new screen"), want: false},
		{name: "preview is not view", body: body("why", "- Add a schema preview", "- nothing"), want: false},
		{name: "apis inside a word", body: body("why", "- Handle rapid pages", "- nothing"), want: false},
		{name: "no scope section", body: "## Context\nschema and screen\n", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := len(schemaUIMixViolations(tc.body)) > 0
			if got != tc.want {
				t.Fatalf("schema-ui-mix violated = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSizingRulesRegisteredAsErrors(t *testing.T) {
	severity := map[string]string{}
	for _, rule := range Rules() {
		severity[rule.ID] = rule.Severity
	}
	for _, id := range sizingRuleIDs {
		if severity[id] != "error" {
			t.Errorf("rule %q severity = %q, want error", id, severity[id])
		}
	}
	if severity["estimate-missing"] != "warning" {
		t.Errorf("estimate-missing severity = %q, want warning", severity["estimate-missing"])
	}
}

package tix

import (
	_ "embed"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

//go:embed ticket-sizing.md
var sizingRubric string

// SizingRubric is the checklist for when a ticket is too big and must be
// split. It is the single source of truth: the draft checks below and the
// agent guidance both point at it, and tix rules prints it.
func SizingRubric() string { return sizingRubric }

// SizingSummary is the compact form of the rubric for tool and command
// descriptions: one line saying the rules exist and are checked, a terse list
// with one "id: rule" line per table row, and the split instruction. The list
// is read from the embedded rubric, so editing a rule there updates every
// description that carries it.
func SizingSummary() string {
	var b strings.Builder
	b.WriteString("Ticket sizing rules apply to every ticket, and tix checks each draft against them. Rules:")
	for _, line := range strings.Split(sizingRubric, "\n") {
		cells := strings.Split(line, "|")
		// A rule row is "| `id` | Rule | ..." and so has an empty first cell.
		if len(cells) < 4 || !strings.HasPrefix(strings.TrimSpace(cells[1]), "`") {
			continue
		}
		id := strings.Trim(strings.Fields(cells[1])[0], "`")
		fmt.Fprintf(&b, "\n- %s: %s", id, strings.TrimSpace(cells[2]))
	}
	b.WriteString("\nIf a ticket would break any rule, split it before calling this tool.")
	return b.String()
}

// TicketTemplate is the canonical shape of a ticket body.
const TicketTemplate = `## Context
Why this work exists: the problem, who has it, and what it blocks.

## Scope
- What this ticket changes, one item per line.

## Out of scope
- What it deliberately leaves alone, so reviewers can hold the line.

## Acceptance criteria
- [ ] One observable, testable statement of done per item.

## Estimate
Estimated changed lines including tests, the packages or files touched, and one line on why it is under about 500.

## Relevant rules
Repo or team rules that apply, or "None."
`

// Rule is one check tix runs on a ticket draft.
type Rule struct {
	ID          string `json:"id"`
	Field       string `json:"field"`
	Description string `json:"description"`
	Severity    string `json:"severity"` // error or warning
}

// Rules is the registry every draft check cites. tix rules prints it.
func Rules() []Rule {
	return []Rule{
		{ID: "title-required", Field: "title", Description: "A ticket needs a non-empty title.", Severity: "error"},
		{ID: "body-required", Field: "body", Description: "A ticket needs a non-empty body.", Severity: "error"},
		{ID: "priority-range", Field: "priority", Description: "Priority is an integer from 0 (most urgent) to 5.", Severity: "error"},
		{ID: "estimate-missing", Field: "body", Description: "A ticket body should have an Estimate section.", Severity: "warning"},
		{ID: "estimate-over-limit", Field: "body", Description: "The Estimate section should state 500 changed lines or fewer.", Severity: "warning"},
		{ID: "scope-too-long", Field: "body", Description: "Scope and Acceptance criteria should each have 6 items or fewer.", Severity: "warning"},
		{ID: "schema-ui-mix", Field: "body", Description: "Scope should not mix schema/API work (migration, schema, endpoint, API) with UI work (screen, page, view, component).", Severity: "warning"},
	}
}

// RuleError is a draft that breaks a registered rule.
type RuleError struct {
	Rule Rule
	Msg  string
}

func (e *RuleError) Error() string {
	return fmt.Sprintf("%s [%s]", e.Msg, e.Rule.ID)
}

// violation reports a broken rule. An id missing from Rules is a bug in tix,
// not in the draft, so it panics.
func violation(id, format string, args ...any) error {
	for _, rule := range Rules() {
		if rule.ID == id {
			return &RuleError{Rule: rule, Msg: fmt.Sprintf(format, args...)}
		}
	}
	panic(fmt.Sprintf("tix: unregistered rule %q", id))
}

// CheckDraft checks a draft's title and body before anything resolves its
// project, parent, or dependencies.
func CheckDraft(title, body string) error {
	if title == "" {
		return violation("title-required", "ticket title is required")
	}
	if body == "" {
		return violation("body-required", "ticket body is required")
	}
	return nil
}

// DraftCheck is one soft check on a ticket draft. It returns nil when the
// draft passes, or a warning-severity RuleError that does not block the add.
type DraftCheck func(title, body string) *RuleError

// maxEstimateLines and maxSectionItems are the sizes past which a draft earns
// a warning.
const (
	maxEstimateLines = 500
	maxSectionItems  = 6
)

var estimateLinesPattern = regexp.MustCompile(`(?i)(\d[\d,]*)\s*(?:changed\s+)?lines`)

// Keyword patterns for schema-ui-mix. Word boundaries keep "preview" from
// matching "view".
var (
	schemaTermPattern = regexp.MustCompile(`(?i)\b(?:migration|schema|endpoint|api)s?\b`)
	uiTermPattern     = regexp.MustCompile(`(?i)\b(?:screen|page|view|component)s?\b`)
)

// warningChecks is the set of warning rules CheckDraftWarnings runs. Each
// check cites a rule registered in Rules.
func warningChecks() []DraftCheck {
	return []DraftCheck{checkEstimateMissing, checkEstimateOverLimit, checkScopeTooLong, checkSchemaUIMix}
}

// markdownSection returns the lines under a "## heading" line, up to the next
// "## " heading, and whether the heading exists. Headings match ignoring case.
func markdownSection(body, heading string) ([]string, bool) {
	var lines []string
	found := false
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			if found {
				break
			}
			found = strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(trimmed, "## ")), heading)
			continue
		}
		if found {
			lines = append(lines, line)
		}
	}
	return lines, found
}

func checkEstimateMissing(title, body string) *RuleError {
	if _, ok := markdownSection(body, "Estimate"); ok {
		return nil
	}
	return warning("estimate-missing", "ticket has no Estimate section")
}

func checkEstimateOverLimit(title, body string) *RuleError {
	lines, ok := markdownSection(body, "Estimate")
	if !ok {
		return nil
	}
	match := estimateLinesPattern.FindStringSubmatch(strings.Join(lines, "\n"))
	if match == nil {
		return nil
	}
	n, err := strconv.Atoi(strings.ReplaceAll(match[1], ",", ""))
	if err != nil || n <= maxEstimateLines {
		return nil
	}
	return warning("estimate-over-limit", "estimate of %d lines is over %d; split the ticket", n, maxEstimateLines)
}

func checkScopeTooLong(title, body string) *RuleError {
	for _, heading := range []string{"Scope", "Acceptance criteria"} {
		lines, _ := markdownSection(body, heading)
		items := 0
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "*") {
				items++
			}
		}
		if items > maxSectionItems {
			return warning("scope-too-long", "%s has %d items, over %d; split the ticket", heading, items, maxSectionItems)
		}
	}
	return nil
}

func checkSchemaUIMix(title, body string) *RuleError {
	lines, _ := markdownSection(body, "Scope")
	scope := strings.Join(lines, "\n")
	if schemaTermPattern.MatchString(scope) && uiTermPattern.MatchString(scope) {
		return warning("schema-ui-mix", "Scope mixes schema/API work with UI work; split them into separate tickets")
	}
	return nil
}

// warning is violation for a rule that must be warning severity.
func warning(id, format string, args ...any) *RuleError {
	return violation(id, format, args...).(*RuleError)
}

// runDraftChecks runs checks in order and collects every warning.
func runDraftChecks(checks []DraftCheck, title, body string) []*RuleError {
	var warnings []*RuleError
	for _, check := range checks {
		if w := check(title, body); w != nil {
			warnings = append(warnings, w)
		}
	}
	return warnings
}

// CheckDraftWarnings returns the warnings a draft earns. Run CheckDraft first:
// a warning describes a draft that is allowed to be filed.
func CheckDraftWarnings(title, body string) []*RuleError {
	return runDraftChecks(warningChecks(), title, body)
}

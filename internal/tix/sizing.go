package tix

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// SizingViolation is one sizing rule a draft breaks, in a form a caller can
// act on without parsing prose: the rule, the section it concerns, what was
// observed against the limit, and one line on how to split.
type SizingViolation struct {
	Rule       string `json:"rule"`
	Section    string `json:"section"`
	Observed   string `json:"observed"`
	Limit      string `json:"limit"`
	Suggestion string `json:"suggestion"`
}

// String renders the violation as "section: observed, max limit [rule]: suggestion".
func (v SizingViolation) String() string {
	return fmt.Sprintf("%s: %s, %s [%s]: %s", v.Section, v.Observed, v.Limit, v.Rule, v.Suggestion)
}

// SizingError is a draft rejected for breaking one or more sizing rules.
type SizingError struct {
	Violations []SizingViolation `json:"violations"`
}

func (e *SizingError) Error() string {
	lines := make([]string, len(e.Violations))
	for i, v := range e.Violations {
		lines[i] = v.String()
	}
	return "ticket is too big: " + strings.Join(lines, "; ")
}

// TicketSizingError is one ticket in a rejected batch.
type TicketSizingError struct {
	Index      int               `json:"index"`
	Title      string            `json:"title"`
	Violations []SizingViolation `json:"violations"`
}

// BatchSizingError is a batch rejected whole because some tickets in it break
// sizing rules. It lists every offending ticket so one resubmission fixes all.
type BatchSizingError struct {
	Tickets []TicketSizingError `json:"tickets"`
}

func (e *BatchSizingError) Error() string {
	lines := make([]string, 0, len(e.Tickets))
	for _, t := range e.Tickets {
		parts := make([]string, len(t.Violations))
		for i, v := range t.Violations {
			parts[i] = v.String()
		}
		lines = append(lines, fmt.Sprintf("tickets[%d] %q: %s", t.Index, t.Title, strings.Join(parts, "; ")))
	}
	return fmt.Sprintf("batch rejected, %d ticket(s) too big, nothing was created: %s", len(e.Tickets), strings.Join(lines, " | "))
}

// JSON renders the error as the machine-readable payload.
func (e *SizingError) JSON() (string, error) { return marshalSizing(e) }

// JSON renders the error as the machine-readable payload.
func (e *BatchSizingError) JSON() (string, error) { return marshalSizing(e) }

func marshalSizing(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("encoding sizing error: %w", err)
	}
	return string(data), nil
}

// CheckSizing runs every sizing rule on body and returns a *SizingError, or
// nil when the draft fits. Run CheckDraft first.
func CheckSizing(body string) error {
	violations := sizingViolations(body)
	if len(violations) == 0 {
		return nil
	}
	return &SizingError{Violations: violations}
}

// CheckBatchSizing checks every draft and reports all that break a rule, so a
// batch is rejected once with the full list instead of one ticket at a time.
func CheckBatchSizing(titles, bodies []string) error {
	var failed []TicketSizingError
	for i, body := range bodies {
		if v := sizingViolations(body); len(v) > 0 {
			failed = append(failed, TicketSizingError{Index: i, Title: titles[i], Violations: v})
		}
	}
	if len(failed) == 0 {
		return nil
	}
	return &BatchSizingError{Tickets: failed}
}

func sizingViolations(body string) []SizingViolation {
	var out []SizingViolation
	out = append(out, estimateViolations(body)...)
	out = append(out, sectionLengthViolations(body)...)
	out = append(out, schemaUIMixViolations(body)...)
	return out
}

func estimateViolations(body string) []SizingViolation {
	// A missing Estimate section is the estimate-missing warning, not a
	// rejection, so there is nothing to measure here.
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
	pieces := (n + maxEstimateLines - 1) / maxEstimateLines
	return []SizingViolation{{
		Rule:       "estimate-over-limit",
		Section:    "estimate",
		Observed:   strconv.Itoa(n),
		Limit:      fmt.Sprintf("max %d", maxEstimateLines),
		Suggestion: fmt.Sprintf("split into at least %d tickets of %d lines or fewer, each added with --split-from", pieces, maxEstimateLines),
	}}
}

func sectionLengthViolations(body string) []SizingViolation {
	sections := []struct{ heading, name string }{
		{"Scope", "scope"},
		{"Acceptance criteria", "acceptance_criteria"},
	}
	var out []SizingViolation
	for _, s := range sections {
		lines, _ := markdownSection(body, s.heading)
		items := 0
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "-") || strings.HasPrefix(trimmed, "*") {
				items++
			}
		}
		if items <= maxSectionItems {
			continue
		}
		pieces := (items + maxSectionItems - 1) / maxSectionItems
		out = append(out, SizingViolation{
			Rule:       "scope-too-long",
			Section:    s.name,
			Observed:   strconv.Itoa(items),
			Limit:      fmt.Sprintf("max %d", maxSectionItems),
			Suggestion: fmt.Sprintf("group the %d items by area into at least %d tickets of %d items or fewer", items, pieces, maxSectionItems),
		})
	}
	return out
}

func schemaUIMixViolations(body string) []SizingViolation {
	lines, _ := markdownSection(body, "Scope")
	scope := strings.Join(lines, "\n")
	schema := schemaTermPattern.FindString(scope)
	ui := uiTermPattern.FindString(scope)
	if schema == "" || ui == "" {
		return nil
	}
	return []SizingViolation{{
		Rule:       "schema-ui-mix",
		Section:    "scope",
		Observed:   fmt.Sprintf("schema term %q and UI term %q", strings.ToLower(schema), strings.ToLower(ui)),
		Limit:      "one layer per ticket",
		Suggestion: "put the schema/API items in one ticket and the UI items in a second that --depends-on it",
	}}
}

package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/waygatetech/tix/internal/tix"
)

func TestReportSizingError(t *testing.T) {
	err := tix.CheckSizing("## Scope\n" + strings.Repeat("- item\n", 8))
	if err == nil {
		t.Fatal("CheckSizing accepted an 8-item scope")
	}
	tests := []struct {
		name     string
		json     bool
		wantOut  string
		wantErrs string
	}{
		{name: "text mode prints nothing and the error carries the facts", wantOut: "", wantErrs: "scope: 8, max 6 [scope-too-long]"},
		{name: "json mode prints the payload", json: true, wantOut: `"rule":"scope-too-long"`, wantErrs: "scope: 8, max 6 [scope-too-long]"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prev := jsonOutput
			jsonOutput = tc.json
			t.Cleanup(func() { jsonOutput = prev })

			var buf bytes.Buffer
			got := reportSizingError(&buf, err)
			if got == nil || !strings.Contains(got.Error(), tc.wantErrs) {
				t.Fatalf("returned error = %v, want it to contain %q", got, tc.wantErrs)
			}
			if tc.wantOut == "" && buf.Len() != 0 {
				t.Fatalf("output = %q, want none", buf.String())
			}
			if !strings.Contains(buf.String(), tc.wantOut) {
				t.Fatalf("output = %q, want it to contain %q", buf.String(), tc.wantOut)
			}
			if tc.json {
				for _, key := range []string{`"section":"scope"`, `"observed":"8"`, `"limit":"max 6"`, `"suggestion":`} {
					if !strings.Contains(buf.String(), key) {
						t.Errorf("output %q lacks %s", buf.String(), key)
					}
				}
			}
		})
	}
}

func TestPrintWarnings(t *testing.T) {
	rule := tix.Rule{ID: "test-warning", Severity: "warning"}
	tests := []struct {
		name     string
		warnings []*tix.RuleError
		want     string
	}{
		{name: "none", want: ""},
		{
			name:     "two",
			warnings: []*tix.RuleError{{Rule: rule, Msg: "first"}, {Rule: rule, Msg: "second"}},
			want:     "warning: first [test-warning]\nwarning: second [test-warning]\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			printWarnings(&buf, tc.warnings)
			if got := buf.String(); got != tc.want {
				t.Fatalf("output = %q, want %q", got, tc.want)
			}
		})
	}
}

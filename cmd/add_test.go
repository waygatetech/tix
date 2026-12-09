package cmd

import (
	"bytes"
	"testing"

	"github.com/waygatetech/tix/internal/tix"
)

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

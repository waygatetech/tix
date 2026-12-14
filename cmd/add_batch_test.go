package cmd

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/waygatetech/tix/internal/tix"
)

func TestReadBatchInput(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr string
		check   func(t *testing.T, got batchInput)
	}{
		{
			name:  "string and integer refs both decode",
			input: `{"project":"acme","tickets":[{"title":"a","body":"b","parent_id":7,"depends_on_ids":["ac-3",4]}]}`,
			check: func(t *testing.T, got batchInput) {
				ticket := got.Tickets[0]
				if got.Project != "acme" || *ticket.ParentID != "7" {
					t.Errorf("got project %q parent %q", got.Project, *ticket.ParentID)
				}
				if len(ticket.DependsOnIDs) != 2 || ticket.DependsOnIDs[0] != "ac-3" || ticket.DependsOnIDs[1] != "4" {
					t.Errorf("depends_on_ids = %v, want [ac-3 4]", ticket.DependsOnIDs)
				}
			},
		},
		{name: "empty tickets", input: `{"project":"acme","tickets":[]}`, wantErr: "tickets is required"},
		{name: "unknown field is rejected", input: `{"tickets":[{"title":"a","body":"b","parent_idx":0}]}`, wantErr: "unknown field"},
		{name: "bad ref type", input: `{"tickets":[{"title":"a","body":"b","parent_id":true}]}`, wantErr: "must be a string or an integer"},
		{name: "not json", input: `nope`, wantErr: "decoding batch input"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readBatchInput(strings.NewReader(tc.input), "")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("readBatchInput: %v", err)
			}
			tc.check(t, got)
		})
	}
}

func TestValidateBatch(t *testing.T) {
	ok := batchTicket{Title: "ok", Body: "## Estimate\n100 lines.\n"}
	big := batchTicket{Title: "big", Body: "## Estimate\n900 lines.\n"}
	idx := func(i int) *int { return &i }
	tests := []struct {
		name      string
		tickets   []batchTicket
		wantErr   string
		wantBatch int // tickets listed in a *tix.BatchSizingError
	}{
		{name: "passes", tickets: []batchTicket{ok, {Title: "child", Body: ok.Body, ParentIndex: idx(0), DependsOnIndexes: []int{0}}}},
		{name: "every oversized ticket is listed", tickets: []batchTicket{big, ok, big}, wantErr: "nothing was created", wantBatch: 2},
		{name: "parent must be earlier", tickets: []batchTicket{{Title: "a", Body: ok.Body, ParentIndex: idx(0)}}, wantErr: "tickets[0]: parent_index"},
		{name: "dependency must be earlier", tickets: []batchTicket{ok, {Title: "b", Body: ok.Body, DependsOnIndexes: []int{1}}}, wantErr: "tickets[1]: depends_on_indexes"},
		{
			name:    "parent_index and parent_id conflict",
			tickets: []batchTicket{ok, {Title: "b", Body: ok.Body, ParentIndex: idx(0), ParentID: refPtr("5")}},
			wantErr: "not both",
		},
		{name: "missing title", tickets: []batchTicket{{Body: ok.Body}}, wantErr: "tickets[0]"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateBatch(tc.tickets)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validateBatch: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
			}
			if tc.wantBatch > 0 {
				var batch *tix.BatchSizingError
				if !errors.As(err, &batch) || len(batch.Tickets) != tc.wantBatch {
					t.Fatalf("err = %v, want a BatchSizingError listing %d tickets", err, tc.wantBatch)
				}
			}
		})
	}
}

func TestBatchPriority(t *testing.T) {
	n := func(i int) *int { return &i }
	tests := []struct {
		name string
		in   *int
		want int
	}{
		{name: "missing defaults", want: 2},
		{name: "in range is kept", in: n(0), want: 0},
		{name: "too high defaults", in: n(9), want: 2},
		{name: "negative defaults", in: n(-1), want: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := batchPriority(tc.in); got != tc.want {
				t.Fatalf("batchPriority = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestReportBatchSizingError(t *testing.T) {
	_, err := validateBatch([]batchTicket{{Title: "big", Body: "## Estimate\n900 lines.\n"}})
	if err == nil {
		t.Fatal("validateBatch accepted an oversized ticket")
	}
	tests := []struct {
		name    string
		json    bool
		wantOut string
	}{
		{name: "text mode prints nothing"},
		{name: "json mode prints the payload", json: true, wantOut: `"rule":"estimate-over-limit"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prev := jsonOutput
			jsonOutput = tc.json
			t.Cleanup(func() { jsonOutput = prev })

			var buf bytes.Buffer
			got := reportBatchSizingError(&buf, err)
			if got == nil {
				t.Fatal("returned nil, want the rejection")
			}
			if tc.wantOut == "" && buf.Len() != 0 {
				t.Fatalf("output = %q, want none", buf.String())
			}
			if !strings.Contains(buf.String(), tc.wantOut) {
				t.Fatalf("output = %q, want it to contain %q", buf.String(), tc.wantOut)
			}
		})
	}
}

func refPtr(s string) *batchRef {
	r := batchRef(s)
	return &r
}

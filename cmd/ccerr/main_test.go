package main

import (
	"github.com/tmc/cc/internal/sessionargs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestFindErrors(t *testing.T) {
	mixed := []ErrRecord{
		{Kind: "tool-error", Tool: "Read", Message: "path missing"},
		{Kind: "interrupted", Message: "[Request interrupted by user]"},
	}
	for _, tt := range []struct {
		name string
		want []ErrRecord
	}{
		{"failed-tools", []ErrRecord{
			{SessionID: "s", Kind: "tool-error", Tool: "Read", Message: "path missing"},
			{SessionID: "s", Kind: "tool-error", Tool: "Edit", Message: "text missing"},
		}},
		{"duplicate-failure", []ErrRecord{{Kind: "tool-error", Tool: "Read", Message: "missing file"}}},
		{"rejected", []ErrRecord{{Kind: "user-reject", Tool: "Write", Message: "The tool use was rejected."}}},
		{"mixed-interrupt", mixed},
		{"mixed-batch", mixed},
		{"successful-stderr", nil},
		{"retried-bash", []ErrRecord{{Kind: "bash-fail", Tool: "Bash", Message: "Exit code 1"}}},
		{"api-error", []ErrRecord{{Kind: "api-error", Message: "Quota exhausted."}}},
		{"standalone", []ErrRecord{
			{Kind: "tool-error", Message: "invalid path"},
			{Kind: "user-reject", Message: "User rejected tool use"},
			{Kind: "interrupted", Message: "[Request interrupted by user]"},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, err := os.Open(filepath.Join("testdata", tt.name+".jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			entries, err := sessionargs.ReadAll(t.Context(), f)
			if err != nil {
				t.Fatal(err)
			}
			if got := findErrors(entries); !slices.Equal(got, tt.want) {
				t.Errorf("findErrors() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

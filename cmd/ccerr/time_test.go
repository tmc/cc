package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/tmc/cc"
)

func TestSparseDiagnosticTime(t *testing.T) {
	for _, tt := range []struct {
		path string
		hour int // UTC hour inherited by the timestamp-less diagnostic
	}{
		{"agent/sessions/test/pi.jsonl", 1},
		{"sparse-codex.jsonl", 1},
		{"sparse-claude.jsonl", 2},
	} {
		t.Run(tt.path, func(t *testing.T) {
			entries, err := cc.ReadFile(t.Context(), filepath.Join("testdata", tt.path))
			if err != nil {
				t.Fatal(err)
			}
			errs := findErrors(entries)
			if len(errs) != 1 {
				t.Fatalf("got %d diagnostics, want 1", len(errs))
			}
			want := time.Date(2026, 1, 1, tt.hour, 0, 0, 0, time.UTC).Local().Format("15:04:05")
			if got := errs[0].Time; got != want {
				t.Errorf("time = %q, want %q", got, want)
			}
		})
	}
}

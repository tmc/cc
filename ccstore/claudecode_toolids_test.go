package ccstore

import (
	"slices"
	"testing"
)

func TestLinkClaudeTools(t *testing.T) {
	// A leading + denotes a call, a leading - a result.
	for _, tt := range []struct {
		name string
		in   []string
		want []string
	}{
		{"interleaved", []string{"+a", "+a", "+b", "-a", "-b", "-a", "-a"}, []string{"+a", "+a__2", "+b", "-a", "-b", "-a__2"}},
		{"forward", []string{"-a", "-a", "-a", "+a", "+a"}, []string{"-a", "-a__2", "+a", "+a__2"}},
		{"orphan", []string{"-x", "-x"}, []string{"-x", "-x"}},
		{"reserved", []string{"+a", "+a", "+a__2", "-a__3", "-a", "-a", "-a__2"}, []string{"+a", "+a__4", "+a__2", "-a__3", "-a", "-a__4", "-a__2"}},
		{"NUL collision", []string{"+id", "+i\x00d", "-i\x00d", "-id", "-id\x00"}, []string{"+id", "+id__2", "-id__2", "-id", "-id__3"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var records []claudeRecord
			for _, s := range tt.in {
				if s[0] == '+' {
					records = append(records, claudeRecord{Role: "assistant", ToolCalls: []claudeToolCall{{ID: s[1:]}}})
				} else {
					records = append(records, claudeRecord{Role: "tool", ToolCallID: s[1:]})
				}
			}
			var got []string
			for _, r := range linkClaudeTools(records) {
				if r.Role == "assistant" {
					got = append(got, "+"+r.ToolCalls[0].ID)
				} else {
					got = append(got, "-"+r.ToolCallID)
				}
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("links = %q, want %q", got, tt.want)
			}
		})
	}
}

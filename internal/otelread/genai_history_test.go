package otelread

import (
	"crypto/sha256"
	"testing"
)

func TestRepeated(t *testing.T) {
	// Each letter stands for a message. Compare positions as well as content.
	for _, tt := range []struct {
		old, next string
		want      int
	}{
		{"", "A", 0},
		{"AA", "AAA", 2},
		{"AB", "AC", 1},
		{"ABC", "BCD", 2},
		{"ABACD", "ACDE", 3},
		{"ABABABA", "ABAC", 3},
		{"ABC", "D", 0},
		{"AB", "", 0},
	} {
		var old [][sha256.Size]byte
		for _, c := range tt.old {
			old = append(old, sha256.Sum256([]byte(string(c))))
		}
		var next []genAIMessage
		for _, c := range tt.next {
			next = append(next, genAIMessage{hash: sha256.Sum256([]byte(string(c)))})
		}
		if got := repeated(old, next); got != tt.want {
			t.Errorf("repeated(%q, %q) = %d, want %d", tt.old, tt.next, got, tt.want)
		}
	}
}

// Package modelrequest identifies the transcript entries that contribute to
// one model usage record.
package modelrequest

import "github.com/tmc/cc/internal/ccmodel"

// Usage returns the usage and optional assistant message that supplied it.
// Synthetic assistant messages describe harness notices, not model requests.
func Usage(e ccmodel.Entry) (*ccmodel.Message, *ccmodel.Usage) {
	if m := e.Message; m != nil {
		if m.Role == "assistant" && m.Model != "<synthetic>" && m.Usage != nil {
			return m, m.Usage
		}
		return nil, nil
	}
	if e.Type == "system" && e.Subtype == "token_count" {
		return nil, e.Usage
	}
	return nil, nil
}

// Index groups the entries of a streamed message into one record. Each
// message without an ID and each unattached usage record starts a new record.
type Index map[string]int

// Record returns the index of the record for m, using next for a new record.
func (x Index) Record(m *ccmodel.Message, next int) int {
	if m != nil && m.ID != "" {
		if i, ok := x[m.ID]; ok {
			return i
		}
		x[m.ID] = next
	}
	return next
}

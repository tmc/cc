package ccfriction

// Counts maps each event kind to its number of occurrences.
type Counts map[string]int

// Count counts the events. Filter the events first for a per-tool or
// per-sidechain view.
func Count(events []Event) Counts {
	c := make(Counts)
	for _, e := range events {
		c[e.Kind]++
	}
	return c
}

// ToolCalls returns the total size of the five outcome buckets.
func (c Counts) ToolCalls() int {
	return c["ok"] + c["failed"] + c["denied"] + c["interrupted"] + c["unanswered"]
}

// Rate is a measured fraction. The original counts are retained even when
// the denominator is zero.
type Rate struct {
	Numerator   int `json:"numerator"`
	Denominator int `json:"denominator"`
}

// Rate returns the fraction for a signal. It returns false for an unknown
// signal or an event used only as a denominator.
func (c Counts) Rate(kind string) (Rate, bool) {
	var den int
	switch kind {
	case "ok", "failed", "denied", "interrupted", "unanswered":
		den = c.ToolCalls()
	case "retry", "recovery":
		den = c["failed"]
	case "interrupt", "correction_heuristic":
		den = c["user_turn"]
	case "compaction", "api_error":
		den = c["model_request"]
	default:
		return Rate{}, false
	}
	return Rate{c[kind], den}, true
}

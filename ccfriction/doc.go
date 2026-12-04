// Package ccfriction measures friction in a normalized coding-agent session.
// FromEntries assigns each assistant tool call one outcome and records the
// model requests and user turns needed to interpret the counts. It retains
// identifiers and harness markers. Tool inputs, prompts and outputs stay in
// the transcript.
//
// The five outcomes are ok, failed, denied, interrupted and unanswered.
// The remaining signals are retry, recovery, interrupt, compaction, api_error
// and correction_heuristic. The last is an experimental English-language
// heuristic that recognizes a redirect following an assistant turn.
//
// Count and Counts.Rate give the numerator and denominator of each rate.
// An empty denominator means the rate is undefined. A compaction rate per
// 100 model requests is 100 times the raw fraction.
package ccfriction

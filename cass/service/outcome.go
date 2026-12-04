package service

import (
	"context"

	"github.com/tmc/cc/cass/store"
)

// UsageByOutcome returns list-price spend and pricing coverage for the matching
// requests, optionally grouped by the goals, workflows or skills of each session.
func (s *Service) UsageByOutcome(ctx context.Context, f store.UsageFilter, by string) (store.OutcomeReport, error) {
	return s.store.UsageByOutcome(ctx, f, by)
}

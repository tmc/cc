package service

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/collector"
	"github.com/tmc/cc/ccfriction"
)

// Friction visits each measured session in ID order. A nonempty sessionID
// selects one exact cass ID. Sessions in an older index become available
// after [Service.RefreshFriction] or a full reindex.
func (s *Service) Friction(ctx context.Context, sessionID string, visit func(cass.FrictionSession) error) error {
	return s.store.Friction(ctx, sessionID, visit)
}

// RefreshFriction re-extracts friction events from indexed session sources.
// If paths are given, only the named files and their descendants are read.
// It returns the number of successfully refreshed sessions.
func (s *Service) RefreshFriction(ctx context.Context, paths ...string) (int, error) {
	if len(paths) == 0 {
		return s.store.RefreshFriction(ctx, collector.FrictionForSource)
	}
	roots := make([]string, len(paths))
	for i, path := range paths {
		abs, err := filepath.Abs(path)
		if err != nil {
			return 0, err
		}
		roots[i] = abs
	}
	return s.store.RefreshFriction(ctx, func(ctx context.Context, id, agent, path string) ([]ccfriction.Event, error) {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		for _, root := range roots {
			rel, err := filepath.Rel(root, abs)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return collector.FrictionForSource(ctx, id, agent, path)
			}
		}
		return nil, nil
	})
}

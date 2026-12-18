package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/collector/har"
	"github.com/tmc/cc/cass/store"
	"github.com/tmc/cc/cass/trajectory"
)

// trajectoryBatch bounds how many calls are held in memory before a write.
const trajectoryBatch = 100

// IndexTrajectories imports the request and response contents of captured
// Messages API calls into the trajectory store, and indexes each call's
// API request metadata, to which the stored call links. Each path is a
// capture file that [har.ReadExchanges] reads, or a directory of them. It
// returns the number of calls read; calls already stored are left unchanged.
func (s *Service) IndexTrajectories(ctx context.Context, paths ...string) (int, error) {
	var files []string
	for _, p := range paths {
		fs, err := captureFiles(p)
		if err != nil {
			return 0, err
		}
		files = append(files, fs...)
	}
	var n, skipped int
	for _, path := range files {
		var calls []trajectory.Call
		var items []trajectory.Item
		var reqs []cass.APIRequest
		flush := func() error {
			if len(calls) == 0 {
				return nil
			}
			if err := s.store.BatchIndexRequests(ctx, reqs); err != nil {
				return err
			}
			err := s.store.SaveTrajectoryCalls(ctx, calls, items)
			calls, items, reqs = calls[:0], items[:0], reqs[:0]
			return err
		}
		err := har.ReadExchanges(path, func(x *har.Exchange) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			c, its, err := trajectory.Split(x.RequestBody, x.ResponseBody)
			if err != nil {
				skipped++
				return nil
			}
			r := &x.Request
			c.APIRequestID, c.SessionID, c.RequestID = r.ID, r.SessionID, r.RequestID
			c.Time, c.Model, c.Purpose = x.Time, r.Model, r.Purpose
			c.ID = c.Key()
			calls = append(calls, c)
			items = append(items, its...)
			reqs = append(reqs, *r)
			n++
			if len(calls) >= trajectoryBatch {
				return flush()
			}
			return nil
		})
		if err == nil {
			err = flush()
		}
		if err != nil {
			return n, fmt.Errorf("import trajectories from %s: %w", filepath.Base(path), err)
		}
	}
	if skipped > 0 {
		s.log.Warn("trajectory import skipped unparseable requests", "count", skipped)
	}
	return n, nil
}

// captureFiles expands a directory to the capture files directly inside it.
func captureFiles(path string) ([]string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat capture: %w", err)
	}
	if !info.IsDir() {
		return []string{path}, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, fmt.Errorf("read capture dir: %w", err)
	}
	var files []string
	for _, e := range entries {
		name := strings.ToLower(e.Name())
		if e.IsDir() {
			continue
		}
		for _, ext := range []string{".json", ".har", ".jsonl", ".proxymansessionv2", ".proxymanlogv2"} {
			if strings.HasSuffix(name, ext) {
				files = append(files, filepath.Join(path, e.Name()))
				break
			}
		}
	}
	return files, nil
}

// TrajectoryCalls returns a session's recorded calls, oldest first.
func (s *Service) TrajectoryCalls(ctx context.Context, sessionID string) ([]trajectory.Call, error) {
	return s.store.TrajectoryCalls(ctx, sessionID)
}

// TrajectoryCall returns a recorded call with its input and output lists.
func (s *Service) TrajectoryCall(ctx context.Context, id string) (trajectory.Call, error) {
	return s.store.TrajectoryCall(ctx, id)
}

// TrajectoryItems returns stored item bodies by hash.
func (s *Service) TrajectoryItems(ctx context.Context, hashes []string) (map[string][]byte, error) {
	return s.store.TrajectoryItems(ctx, hashes)
}

// SearchTrajectoryItems runs a full-text query over stored items.
func (s *Service) SearchTrajectoryItems(ctx context.Context, query string, limit int) ([]trajectory.Item, error) {
	return s.store.SearchTrajectoryItems(ctx, query, limit)
}

// TrajectoryStats reports the size of the trajectory store.
func (s *Service) TrajectoryStats(ctx context.Context) (store.TrajectoryStats, error) {
	return s.store.TrajectoryStats(ctx)
}

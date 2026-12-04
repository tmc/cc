package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"syscall"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccfriction"
	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/internal/indexredact"
)

// StandaloneBackend provides indexing, search and friction queries for a
// selected SQLite or DuckDB backend. A file-backed DuckDB index needs
// exclusive access for BatchIndex, Delete and Close. A conflicting call
// returns an error wrapping syscall.EBUSY and can be retried.
type StandaloneBackend struct {
	b        frictionBackend
	redactor *ccredact.Redactor
	ops      *duckOperations
}

// Replacing the backing file requires every operation on the old database
// handle to finish, including friction callbacks that hold a read snapshot.
type duckOperations struct {
	mu     sync.RWMutex
	closed bool
}

var errDuckBusy = fmt.Errorf("duckdb backend in use, retry operation: %w", syscall.EBUSY)

func (ops *duckOperations) enter(write bool) (leave func(), err error) {
	if ops == nil {
		return func() {}, nil
	}
	if write {
		if !ops.mu.TryLock() {
			return nil, errDuckBusy
		}
		leave = ops.mu.Unlock
	} else {
		if !ops.mu.TryRLock() {
			return nil, errDuckBusy
		}
		leave = ops.mu.RUnlock
	}
	if ops.closed {
		leave()
		return nil, sql.ErrConnDone
	}
	return leave, nil
}

// NewWithConfig opens a StandaloneBackend using the given BackendConfig.
// This is the entry point for selecting between SQLite variants and DuckDB.
func NewWithConfig(cfg BackendConfig) (*StandaloneBackend, error) {
	r, err := indexredact.New()
	if err != nil {
		return nil, err
	}
	b, err := openBackend(cfg, r)
	if err != nil {
		return nil, err
	}
	s := &StandaloneBackend{b: b, redactor: r}
	if path, _, _ := strings.Cut(cfg.Path, "?"); cfg.Kind == BackendDuckDB && path != "" && path != ":memory:" {
		s.ops = new(duckOperations)
	}
	return s, nil
}

// BatchIndex delegates to the underlying backend.
func (s *StandaloneBackend) BatchIndex(ctx context.Context, sessions []cass.Session) error {
	leave, err := s.ops.enter(true)
	if err != nil {
		return err
	}
	defer leave()
	return s.b.BatchIndex(ctx, sessions)
}

// Delete removes sessions matching the filter. SQLite erases their database
// pages. File-backed DuckDB rewrites the index from the surviving rows.
func (s *StandaloneBackend) Delete(ctx context.Context, filter cass.DeleteFilter) error {
	leave, err := s.ops.enter(true)
	if err != nil {
		return err
	}
	defer leave()
	return s.b.Delete(ctx, filter)
}

// Search delegates to the underlying backend.
func (s *StandaloneBackend) Search(ctx context.Context, req cass.SearchRequest) (*cass.SearchResult, error) {
	leave, err := s.ops.enter(false)
	if err != nil {
		return nil, err
	}
	defer leave()
	return s.b.Search(ctx, req)
}

// SessionCount delegates to the underlying backend.
func (s *StandaloneBackend) SessionCount(ctx context.Context) (int, error) {
	leave, err := s.ops.enter(false)
	if err != nil {
		return 0, err
	}
	defer leave()
	return s.b.SessionCount(ctx)
}

// BackendStats returns index size metrics if the backend supports it.
func (s *StandaloneBackend) BackendStats(ctx context.Context) (Stats, error) {
	leave, err := s.ops.enter(false)
	if err != nil {
		return Stats{}, err
	}
	defer leave()
	if st, ok := s.b.(Statter); ok {
		return st.BackendStats(ctx)
	}
	n, err := s.b.SessionCount(ctx)
	return Stats{TotalRows: int64(n)}, err
}

// Close releases the backend resources.
func (s *StandaloneBackend) Close() error {
	if s.ops != nil {
		if !s.ops.mu.TryLock() {
			return errDuckBusy
		}
		defer s.ops.mu.Unlock()
		if s.ops.closed {
			return nil
		}
		s.ops.closed = true
	}
	return s.b.Close()
}

// Friction visits measured sessions in ID order, or one exact session ID.
func (s *StandaloneBackend) Friction(ctx context.Context, sessionID string, visit func(cass.FrictionSession) error) error {
	leave, err := s.ops.enter(false)
	if err != nil {
		return err
	}
	defer leave()
	return readFriction(ctx, s.b.sqlDB(), sessionID, visit)
}

// RefreshFriction replaces friction events in place, as in [DB.RefreshFriction].
func (s *StandaloneBackend) RefreshFriction(ctx context.Context, load func(ctx context.Context, id, agent, path string) ([]ccfriction.Event, error)) (int, error) {
	leave, err := s.ops.enter(false)
	if err != nil {
		return 0, err
	}
	defer leave()
	return refreshFriction(ctx, s.b.sqlDB(), s.redactor, load)
}

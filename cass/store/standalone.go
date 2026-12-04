package store

import (
	"context"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccfriction"
	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/internal/indexredact"
)

// StandaloneBackend provides indexing, search and friction queries for a
// selected SQLite or DuckDB backend.
type StandaloneBackend struct {
	b        frictionBackend
	redactor *ccredact.Redactor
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
	return &StandaloneBackend{b: b, redactor: r}, nil
}

// BatchIndex delegates to the underlying backend.
func (s *StandaloneBackend) BatchIndex(ctx context.Context, sessions []cass.Session) error {
	return s.b.BatchIndex(ctx, sessions)
}

// Delete removes sessions matching the filter. SQLite erases their database
// pages. DuckDB checkpoints its WAL but can retain text in unused data blocks.
func (s *StandaloneBackend) Delete(ctx context.Context, filter cass.DeleteFilter) error {
	return s.b.Delete(ctx, filter)
}

// Search delegates to the underlying backend.
func (s *StandaloneBackend) Search(ctx context.Context, req cass.SearchRequest) (*cass.SearchResult, error) {
	return s.b.Search(ctx, req)
}

// SessionCount delegates to the underlying backend.
func (s *StandaloneBackend) SessionCount(ctx context.Context) (int, error) {
	return s.b.SessionCount(ctx)
}

// BackendStats returns index size metrics if the backend supports it.
func (s *StandaloneBackend) BackendStats(ctx context.Context) (Stats, error) {
	if st, ok := s.b.(Statter); ok {
		return st.BackendStats(ctx)
	}
	n, err := s.b.SessionCount(ctx)
	return Stats{TotalRows: int64(n)}, err
}

// Close releases the backend resources.
func (s *StandaloneBackend) Close() error {
	return s.b.Close()
}

// Friction visits measured sessions in ID order, or one exact session ID.
func (s *StandaloneBackend) Friction(ctx context.Context, sessionID string, visit func(cass.FrictionSession) error) error {
	return readFriction(ctx, s.b.sqlDB(), sessionID, visit)
}

// RefreshFriction replaces friction events in place, as in [DB.RefreshFriction].
func (s *StandaloneBackend) RefreshFriction(ctx context.Context, load func(ctx context.Context, id, agent, path string) ([]ccfriction.Event, error)) (int, error) {
	return refreshFriction(ctx, s.b.sqlDB(), s.redactor, load)
}

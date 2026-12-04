package service

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/collector"
	"github.com/tmc/cc/cass/store"
)

// Memory returns indexed memory documents and their session read counts.
func (s *Service) Memory(ctx context.Context, q store.MemoryQuery) ([]store.MemoryRow, error) {
	return s.store.Memory(ctx, q)
}

// Decisions returns matching decisions, newest first.
func (s *Service) Decisions(ctx context.Context, q cass.DecisionQuery) ([]cass.Decision, error) {
	return s.store.Decisions(ctx, q)
}

// HasDecisionSource reports whether the session index ties a decision to this
// exact entry and relative sidechain transcript.
func (s *Service) HasDecisionSource(ctx context.Context, sessionID, sidechain, entryUUID string) (bool, error) {
	return s.store.HasDecisionSource(ctx, sessionID, sidechain, entryUUID)
}

type memoryScope struct {
	root, project string
}

func (s *Service) memoryScope(path string) (memoryScope, *collector.ClaudeCode) {
	for _, col := range s.collectors {
		if c, ok := col.(*collector.ClaudeCode); ok {
			if root, project := c.MemoryScope(path); root != "" {
				return memoryScope{root, project}, c
			}
		}
	}
	return memoryScope{}, nil
}

func (m memoryScope) containsMemoryPath(path string) bool {
	if m.project == "" {
		return false
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(filepath.Join(m.root, m.project, "memory"), path)
	return err == nil && filepath.IsLocal(rel)
}

// Refresh a scope only after its entire inventory has been read. A successful
// empty inventory removes the old documents, including their search postings.
func (s *Service) indexMemory(ctx context.Context, scopes map[memoryScope]bool) error {
	for m := range scopes {
		var files []cass.MemoryFile
		var err error
		if m.project == "" {
			files, err = collector.ScanMemoryFiles(ctx, m.root)
		} else if scopes[memoryScope{root: m.root}] {
			continue
		} else {
			files, err = collector.ScanProjectMemory(ctx, filepath.Join(m.root, m.project))
		}
		if err != nil {
			return fmt.Errorf("scan memory: %w", err)
		}
		if err := s.store.ReplaceMemoryFiles(ctx, m.root, m.project, files); err != nil {
			return fmt.Errorf("index memory: %w", err)
		}
	}
	return nil
}

func (s *Service) indexDetectedMemory(ctx context.Context, extraPaths []string) error {
	scopes := make(map[memoryScope]bool)
	for _, col := range s.collectors {
		if c, ok := col.(*collector.ClaudeCode); ok {
			root, _ := c.MemoryScope("")
			if root == "" {
				continue
			}
			if _, err := os.Stat(root); os.IsNotExist(err) {
				continue
			} else if err != nil {
				return err
			}
			scopes[memoryScope{root: root}] = true
		}
	}
	for _, path := range extraPaths {
		if m, _ := s.memoryScope(path); m.root != "" {
			scopes[m] = true
		}
	}
	return s.indexMemory(ctx, scopes)
}

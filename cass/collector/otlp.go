package collector

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccusage"
	"github.com/tmc/cc/internal/indexredact"
	"github.com/tmc/cc/internal/otelread"
)

// OTLP collects sessions from an OpenTelemetry Collector file exporter.
// The spool holds uncompressed OTLP/JSON trace batches, one batch per line.
// A session may span several batches or rotated files.
type OTLP struct {
	// Root overrides CASS_OTLP_DIR, which defaults to ~/.cass/otlp.
	Root string
}

// Name returns the collector slug "otlp".
func (*OTLP) Name() string { return "otlp" }

// SpoolDir returns the absolute path to the configured spool.
func (c *OTLP) SpoolDir() (string, error) {
	root := cmp.Or(c.Root, os.Getenv("CASS_OTLP_DIR"))
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(home, ".cass", "otlp")
	}
	return filepath.Abs(root)
}

// Detect reports whether the configured spool directory exists.
func (c *OTLP) Detect(ctx context.Context) (*cass.DetectionResult, error) {
	result := &cass.DetectionResult{Agent: c.Name()}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	path, err := c.SpoolDir()
	if err != nil {
		return result, err
	}
	root, err := otlpDir(path)
	if err != nil || root == "" {
		return result, err
	}
	result.Found = true
	result.Paths = []string{root}
	return result, nil
}

// otlpDir returns the canonical path used in session IDs. An absent
// directory disables the collector.
func otlpDir(path string) (string, error) {
	root, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("OTLP spool %s is not a directory", root)
	}
	return root, nil
}

// Scan emits each conversation ten minutes after its last span ended.
// Later scans include late-arriving spans in the same session. The spool
// is read in full so a new batch can extend a conversation from older files.
func (c *OTLP) Scan(ctx context.Context, cfg cass.ScanConfig, out chan<- cass.Session) error {
	defer close(out)
	paths := cfg.Paths
	if len(paths) == 0 {
		det, err := c.Detect(ctx)
		if err != nil {
			return err
		}
		paths = det.Paths
	}
	now := time.Now()
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		root, err := otlpDir(path)
		if err != nil {
			return err
		}
		if root != "" {
			if err := scanOTLP(ctx, root, cfg, now, out); err != nil {
				return err
			}
		}
	}
	return nil
}

// spoolSource tracks a stable display path and the newest write among files
// that contribute spans to the same session.
type spoolSource struct {
	first string
	mtime time.Time
}

func (s spoolSource) merge(t spoolSource) spoolSource {
	if s.first == "" || (t.first != "" && t.first < s.first) {
		s.first = t.first
	}
	if t.mtime.After(s.mtime) {
		s.mtime = t.mtime
	}
	return s
}

func scanOTLP(ctx context.Context, root string, cfg cass.ScanConfig, now time.Time, out chan<- cass.Session) error {
	var dec otelread.Decoder
	files := make(map[string]spoolSource)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path != root && strings.HasPrefix(entry.Name(), ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		ids, err := dec.Add(f)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		file := spoolSource{first: path, mtime: info.ModTime()}
		for _, id := range ids {
			files[id] = files[id].merge(file)
		}
		return nil
	})
	if err != nil {
		return err
	}
	sessions, err := dec.Sessions()
	if err != nil {
		return fmt.Errorf("read OTLP sessions from %s: %w", root, err)
	}
	// A conversation can inherit its ID from an invoke_agent span in
	// another file. Keep every contributing file in the incremental test.
	sources := make(map[string]spoolSource, len(sessions))
	changed := make(map[string]time.Time)
	for _, tr := range sessions {
		var src spoolSource
		for _, id := range tr.InputIDs {
			src = src.merge(files[id])
		}
		sources[tr.ID] = src
		for _, id := range tr.InputIDs {
			if src.mtime.After(changed[id]) {
				changed[id] = src.mtime
			}
		}
	}
	for _, tr := range sessions {
		if err := ctx.Err(); err != nil {
			return err
		}
		src := sources[tr.ID]
		ready := cmp.Or(tr.EndedAt, src.mtime).Add(10 * time.Minute)
		if now.Before(ready) {
			continue
		}
		// A late parent can claim only part of a trace. Refresh every
		// partition that shared the old key, as well as sessions that
		// became quiet without another write.
		modified := ready
		for _, id := range tr.InputIDs {
			if changed[id].After(modified) {
				modified = changed[id]
			}
		}
		if modified.Before(cfg.Since) {
			continue
		}
		s, err := otlpSession(root, src.first, tr)
		if err != nil {
			return err
		}
		if cfg.Project != "" && !matchProject(s, cfg.Project) {
			continue
		}
		// Rows previously indexed by trace ID lose their identity when
		// all their spans have joined named conversations. The store can
		// remove those rows atomically with this session's replacement.
		var supersedes []string
		for _, id := range tr.InputIDs {
			if _, present := sources[id]; !present {
				supersedes = append(supersedes, otlpID(root, id))
			}
		}
		if len(supersedes) != 0 {
			s.Metadata["otlp_supersedes"] = supersedes
		}
		select {
		case out <- s:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// otlpID survives rotation of the source file.
func otlpID(root, id string) string {
	return sessionID("otlp\x00" + root + "\x00" + id)
}

func otlpSession(root, file string, tr otelread.Session) (cass.Session, error) {
	entries, err := indexredact.Entries(tr.Entries)
	if err != nil {
		return cass.Session{}, err
	}
	path := file + "#" + tr.ID
	sum := cc.Summarize(path, entries)
	records := ccusage.FromEntries("otlp", tr.Entries)
	s := cass.Session{
		ID:         otlpID(root, tr.ID),
		Agent:      "otlp",
		NativeID:   tr.NativeID,
		Title:      cmp.Or(truncateTitle(cleanGeneratedTitle(sum.FirstPrompt)), tr.ID),
		Workspace:  sum.CWD,
		Branch:     sum.GitBranch,
		SourcePath: path,
		StartedAt:  tr.StartedAt,
		EndedAt:    tr.EndedAt,
		Stats:      extractStats(tr.Entries, records),
		Usage:      cass.UsageEvents(records),
		Metadata:   map[string]any{},
	}
	if tr.NativeID != "" {
		s.Metadata["claude_session"] = tr.NativeID
	}
	if sum.Model != "" {
		s.Metadata["model"] = sum.Model
	}
	if !s.StartedAt.IsZero() && s.EndedAt.After(s.StartedAt) {
		s.Stats.DurationSecs = int(s.EndedAt.Sub(s.StartedAt).Seconds())
	}
	for _, e := range entries {
		if e.Message == nil {
			continue
		}
		text := otlpMessageText(e.Message)
		if text != "" {
			s.Messages = append(s.Messages, cass.Message{
				ID: e.UUID, Role: e.Message.Role, Content: text, CreatedAt: e.Timestamp,
			})
		}
	}
	if len(s.Messages) == 0 {
		s.Title = tr.ID
		s.Metadata["content"] = "none"
	}
	return s, nil
}

// TextContent includes tool names and IDs when called on a bare tool_use or
// tool_result block. A span reporting only a call ID is usage metadata.
func otlpMessageText(m *cc.Message) string {
	blocks := m.ContentBlocks()
	if len(blocks) == 0 {
		return m.TextContent()
	}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if b.Text == "" {
				continue
			}
		case "thinking":
			if b.Thinking == "" {
				continue
			}
		case "tool_use":
			if len(b.Input) == 0 {
				continue
			}
		case "tool_result":
			if b.Content == "" && len(b.ContentRaw) == 0 {
				continue
			}
		}
		return m.TextContent()
	}
	return ""
}

package collector

import (
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/ccstore"
	"github.com/tmc/cc/internal/indexredact"
)

// Seshi collects sessions from a local seshi store.
// Its layout and normalized event types are provided by [ccstore].
type Seshi struct {
	// Root is the store directory or its file:// URL.
	// An empty Root uses SESHI_STORE__URL when it names a local store.
	Root string
}

// Name returns the collector slug "seshi".
func (*Seshi) Name() string { return "seshi" }

func (c *Seshi) location() string {
	if c.Root != "" {
		return c.Root
	}
	loc := os.Getenv("SESHI_STORE__URL")
	if strings.Contains(loc, "://") && !strings.HasPrefix(loc, "file://") {
		return ""
	}
	return loc
}

// Detect reports whether the configured local store is present.
func (c *Seshi) Detect(ctx context.Context) (*cass.DetectionResult, error) {
	result := &cass.DetectionResult{Agent: c.Name()}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	root, err := openSeshiStore(c.location())
	if err != nil || root == nil {
		return result, err
	}
	defer root.Close()
	result.Found = true
	result.Paths = []string{root.Name()}
	return result, nil
}

// openSeshiStore returns nil for an absent store or an unrelated local path.
func openSeshiStore(loc string) (*os.Root, error) {
	if loc == "" {
		return nil, nil
	}
	if strings.Contains(loc, "://") {
		u, err := url.Parse(loc)
		if err != nil || u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") ||
			u.User != nil || u.RawQuery != "" || u.Fragment != "" || !filepath.IsAbs(u.Path) {
			return nil, errors.New("seshi store requires a local path or file URL")
		}
		loc = u.Path
	}
	dir, err := filepath.Abs(loc)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.IsDir()) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// The source path identifies this import on a later retraction, including
	// when one invocation reached the store through a symlink.
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	found, err := isSeshiStore(root)
	if err != nil || !found {
		root.Close()
		return nil, err
	}
	return root, nil
}

func isSeshiStore(root *os.Root) (bool, error) {
	b, err := root.ReadFile("seshi.json")
	if errors.Is(err, fs.ErrNotExist) {
		// An owners-only copy has no layout marker.
		dirs, _ := fs.Glob(root.FS(), "owners/*/sessions")
		for _, dir := range dirs {
			if info, err := root.Stat(dir); err == nil && info.IsDir() {
				return true, nil
			}
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var marker ccstore.Marker
	if err := json.Unmarshal(b, &marker); err != nil {
		return false, fmt.Errorf("read %s/seshi.json: %w", root.Name(), err)
	}
	if (marker.Schema != "seshi/layout/1" && marker.Schema != "seshi/layout/2") || marker.TraceSchema != "seshi/trace/1" {
		return false, fmt.Errorf("unsupported seshi layout %q or trace schema %q", marker.Schema, marker.TraceSchema)
	}
	return true, nil
}

// Scan reads the published traces in each local store and closes out.
// A malformed session is skipped as a unit.
func (c *Seshi) Scan(ctx context.Context, cfg cass.ScanConfig, out chan<- cass.Session) error {
	defer close(out)
	paths := cfg.Paths
	if len(paths) == 0 {
		paths = []string{c.location()}
	}
	for _, loc := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		root, err := openSeshiStore(loc)
		if err != nil {
			return err
		}
		if root == nil {
			continue
		}
		err = scanSeshiStore(ctx, root, cfg, out)
		root.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func scanSeshiStore(ctx context.Context, root *os.Root, cfg cass.ScanConfig, out chan<- cass.Session) error {
	owners, err := fs.ReadDir(root.FS(), "owners")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, owner := range owners {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !owner.IsDir() {
			continue
		}
		dir := path.Join("owners", owner.Name(), "sessions")
		archives, err := fs.ReadDir(root.FS(), dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, archive := range archives {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !archive.IsDir() {
				continue
			}
			name, err := ccstore.MetadataKey(owner.Name(), archive.Name())
			if err != nil {
				continue
			}
			if err := scanSeshiPointer(ctx, root, name, owner.Name(), archive.Name(), cfg, out); err != nil {
				return err
			}
		}
	}
	return nil
}

func scanSeshiPointer(ctx context.Context, root *os.Root, name, owner, archive string, cfg cass.ScanConfig, out chan<- cass.Session) error {
	if !cfg.Since.IsZero() {
		info, err := root.Stat(name)
		if err != nil || info.ModTime().Before(cfg.Since) {
			return nil
		}
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return nil
	}
	var p struct {
		ccstore.Metadata
		Agent string // Before seshi 0.16, format was called agent.
	}
	if json.Unmarshal(data, &p) != nil || p.Schema != "seshi/metadata/1" {
		return nil
	}
	p.Format = cmp.Or(p.Format, p.Agent)
	id := ccstore.ArchiveID(owner, p.Format, p.SessionID)
	if p.Owner != owner || p.ArchiveID != archive || id != archive || p.Format == "" {
		return nil
	}

	sourcePath := filepath.Join(root.Name(), filepath.FromSlash(name))
	if p.Status == "redacted" && p.Head == "" && p.Traces != nil && len(p.Traces) == 0 && cfg.DeleteSession != nil {
		return cfg.DeleteSession(archive, sourcePath)
	}
	if p.Status != "stored" || p.Head == "" {
		return nil
	}
	// Start at the last complete trace and append its continuations through
	// head. The first available trace can itself continue a dropped prefix.
	start, end := 0, 0
	for i, ref := range p.Traces {
		if ref.Continuation == nil {
			start = i
		}
		if ref.ContentHash == p.Head {
			end = i + 1
			break
		}
	}
	if end == 0 {
		return nil
	}
	s := cass.Session{
		ID: archive, NativeID: cmp.Or(seshiValue(p.NativeSessionID), p.SessionID),
		Agent: "seshi", SourcePath: sourcePath, Branch: seshiValue(p.Branch),
		Metadata: map[string]any{"owner": owner, "session_id": p.SessionID, "format": p.Format},
	}
	tools, err := indexredact.NewTranscript()
	if err != nil {
		return err
	}
	for _, ref := range p.Traces[start:end] {
		if err := ctx.Err(); err != nil {
			return err
		}
		traceKey, err := ccstore.TraceKey(owner, archive, ref.ContentHash)
		if err != nil {
			return nil
		}
		trace, err := readSeshiTrace(root, traceKey, ref.ContentHash)
		if err != nil || trace.Format != p.Format {
			return nil
		}
		if err := redactSeshiTools(trace, tools); err != nil {
			return err
		}
		if !appendSeshiTrace(&s, trace) {
			return nil
		}
	}
	s.Title = cmp.Or(s.Title, p.SessionID, archive)
	project := seshiValue(p.Project)
	s.Workspace = cmp.Or(s.Workspace, project)
	if s.StartedAt.IsZero() {
		s.StartedAt = seshiTime(p.CreatedAt)
	}
	if s.EndedAt.IsZero() {
		s.EndedAt = seshiTime(cmp.Or(p.ActiveAt, p.UpdatedAt))
	}
	if !s.StartedAt.IsZero() && s.EndedAt.After(s.StartedAt) {
		s.Stats.DurationSecs = int(s.EndedAt.Sub(s.StartedAt).Seconds())
	}
	if cfg.Project != "" && !matchProject(s, cfg.Project) && !strings.Contains(strings.ToLower(project), strings.ToLower(cfg.Project)) {
		return nil
	}
	select {
	case out <- s:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func readSeshiTrace(root *os.Root, name, hash string) (*ccstore.Trace, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	var tr struct {
		ccstore.Trace
		Agent string // Before seshi 0.16, format was called agent.
	}
	dec := json.NewDecoder(z)
	if err := dec.Decode(&tr); err != nil {
		return nil, err
	}
	// Read to EOF to reject trailing JSON and verify the gzip checksum.
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("invalid end of seshi trace")
	}
	if tr.Schema != "seshi/trace/1" || tr.ContentHash != hash || tr.Source == "" || tr.Events == nil {
		return nil, errors.New("invalid seshi trace")
	}
	for i, event := range tr.Events {
		if event.Index != i {
			return nil, fmt.Errorf("seshi event %d has index %d", i, event.Index)
		}
		switch event.Role {
		case "user", "assistant", "tool_call", "tool_result", "system", "observation", "reasoning":
		default:
			return nil, fmt.Errorf("seshi event %d has unknown role %q", i, event.Role)
		}
	}
	tr.Format = cmp.Or(tr.Format, tr.Agent)
	return &tr.Trace, nil
}

func seshiTime(value string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, value)
	return t
}

// Redact tool calls while their arguments and result IDs are still available.
// The caller shares the transcript across a session's continuations.
func redactSeshiTools(tr *ccstore.Trace, tools *ccredact.Transcript) error {
	if tools == nil {
		return nil
	}
	for i := range tr.Events {
		e := &tr.Events[i]
		switch e.Role {
		case "tool_call":
			input := strings.TrimSpace(strings.TrimPrefix(e.Text, seshiValue(e.ToolName)))
			if !json.Valid([]byte(input)) {
				input = ""
			}
			block, err := indexToolBlock(tools, cc.ContentBlock{Type: "tool_use", ID: seshiValue(e.ToolCallID), Name: seshiValue(e.ToolName), Input: json.RawMessage(input)})
			if err != nil {
				return err
			}
			if len(block.Input) != 0 && string(block.Input) != input {
				e.Text = block.Name + " " + string(block.Input)
			}
		case "tool_result":
			block, err := indexToolBlock(tools, cc.ContentBlock{Type: "tool_result", ToolUseID: seshiValue(e.ToolCallID), Content: e.Text})
			if err != nil {
				return err
			}
			e.Text = block.Content
		}
	}
	return nil
}

func appendSeshiTrace(s *cass.Session, tr *ccstore.Trace) bool {
	var cwd, branch, model string
	for key, dst := range map[string]*string{"cwd": &cwd, "git_branch": &branch, "model": &model} {
		if raw := tr.Metadata[key]; raw != nil && json.Unmarshal(raw, dst) != nil {
			return false
		}
	}
	s.Workspace = cmp.Or(cwd, s.Workspace)
	s.Branch = cmp.Or(s.Branch, seshiValue(tr.Branch), branch)
	s.Metadata["source"] = tr.Source
	if model != "" {
		s.Metadata["model"] = model
	}
	if t := seshiTime(seshiValue(tr.StartedAt)); !t.IsZero() && (s.StartedAt.IsZero() || t.Before(s.StartedAt)) {
		s.StartedAt = t
	}
	if t := seshiTime(seshiValue(tr.EndedAt)); t.After(s.EndedAt) {
		s.EndedAt = t
	}
	for _, e := range tr.Events {
		switch e.Role {
		case "user":
			s.Stats.Turns++
			if s.Title == "" {
				s.Title = truncateTitle(cleanGeneratedTitle(indexText(e.Text)))
			}
		case "tool_call":
			s.Stats.ToolCalls++
			if s.Stats.ToolBreakdown == nil {
				s.Stats.ToolBreakdown = make(map[string]int)
			}
			if name := seshiValue(e.ToolName); name != "" {
				s.Stats.ToolBreakdown[name]++
			}
		}
		s.Messages = append(s.Messages, cass.Message{
			ID: tr.ContentHash + ":" + strconv.Itoa(e.Index), Role: e.Role,
			Content: e.Text, CreatedAt: seshiTime(seshiValue(e.Timestamp)),
		})
	}
	addSeshiUsage(s, tr.Format, tr.LLMCalls)
	return true
}

func seshiValue[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

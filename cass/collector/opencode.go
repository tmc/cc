package collector

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/ccusage"
	"github.com/tmc/cc/internal/opencoderead"
)

// OpenCode collects sessions from the OpenCode database and legacy JSON storage.
type OpenCode struct {
	// Root overrides the data home, storage directory, or database path.
	Root string
}

// Name returns the agent slug "opencode".
func (c *OpenCode) Name() string { return "opencode" }

// Detect reports whether opencode session data is present on the system.
func (c *OpenCode) Detect(ctx context.Context) (*cass.DetectionResult, error) {
	root, err := c.root()
	if err != nil {
		return &cass.DetectionResult{Agent: c.Name()}, nil
	}
	for _, p := range []string{filepath.Join(root, "opencode.db"), filepath.Join(root, "storage", "session"), filepath.Join(root, "session"), root} {
		file, _, db := opencoderead.DatabasePath(p)
		if info, err := os.Stat(file); err == nil && (db || info.IsDir() && filepath.Base(p) == "session" || !info.IsDir() && opencoderead.IsSessionPath(p)) {
			return &cass.DetectionResult{Agent: c.Name(), Found: true, Paths: []string{root}}, nil
		}
	}
	return &cass.DetectionResult{Agent: c.Name()}, nil
}

// Scan walks opencode storage paths and sends decoded sessions to out.
// It closes out when scanning completes.
func (c *OpenCode) Scan(ctx context.Context, config cass.ScanConfig, out chan<- cass.Session) error {
	defer close(out)

	paths := config.Paths
	if len(paths) == 0 {
		root, err := c.root()
		if err != nil {
			return err
		}
		paths = []string{root}
	}

	seen := make(map[string]bool)
	for _, root := range paths {
		headers, err := opencoderead.Discover(ctx, root, config.Since)
		if err != nil {
			return err
		}
		for _, s := range headers {
			if seen[s.ID] {
				continue
			}
			sess, err := c.parseSession(ctx, s.SourcePath)
			if err != nil && sess.ID == "" {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if _, _, db := opencoderead.DatabasePath(s.SourcePath); db {
					return err
				}
				continue
			}
			if config.Project != "" && !matchProject(sess, config.Project) {
				continue
			}
			seen[s.ID] = true
			select {
			case out <- sess:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return nil
}

func (c *OpenCode) parseSession(ctx context.Context, path string) (cass.Session, error) {
	sf, err := opencoderead.ReadSession(ctx, path)
	if err != nil && (sf.ID == "" || ctx.Err() != nil) {
		return cass.Session{}, err
	}
	entries := cc.OwnEntries(sf.Entries())
	tr := summarizeOpenCode(sf)
	messages, stats, meta := tr.messages, tr.stats, tr.meta
	if sf.Version != "" {
		meta["version"] = sf.Version
	}
	if sf.ProjectID != "" {
		meta["project_id"] = sf.ProjectID
	}
	if sf.Slug != "" {
		meta["slug"] = sf.Slug
	}
	if sf.ParentID != "" {
		meta["parent_id"] = sf.ParentID
		meta["session_links"] = []cass.SessionLink{{
			Kind:          "opencode",
			Action:        "parent",
			SourceSession: sf.ID,
			TargetSession: sf.ParentID,
		}}
	}
	if sf.Fork.SessionID != "" {
		meta["forked_from_id"] = sf.Fork.SessionID
		links, _ := meta["session_links"].([]cass.SessionLink)
		meta["session_links"] = append(links, cass.SessionLink{Kind: "opencode", Action: "fork", SourceSession: sf.ID, TargetSession: sf.Fork.SessionID})
	}
	if sf.Summary.Files != 0 {
		stats.FilesEdited = sf.Summary.Files
	}
	if sf.Summary.Additions != 0 {
		stats.LinesWritten = sf.Summary.Additions
	}

	started := unixMillis(sf.Time.Created)
	ended := unixMillis(sf.Time.Updated)
	if started.IsZero() && len(messages) > 0 {
		started = messages[0].CreatedAt
	}
	if ended.IsZero() && len(messages) > 0 {
		ended = messages[len(messages)-1].CreatedAt
	}
	if !started.IsZero() && !ended.IsZero() {
		stats.DurationSecs = int(ended.Sub(started).Seconds())
	}

	title := strings.TrimSpace(sf.Title)
	if title == "" {
		title = titleFromMessages(messages)
	}

	sess := cass.Session{
		ID:          sf.ID,
		NativeID:    sf.ID,
		MemoryReads: memoryReads(entries),
		Friction:    frictionEvents(c.Name(), entries),
		Agent:       c.Name(),
		Title:       title,
		Workspace:   sf.Directory,
		SourcePath:  path,
		StartedAt:   started,
		EndedAt:     ended,
		Messages:    messages,
		Stats:       stats,
		Usage:       tr.usage,
		Skills:      tr.skills,
		Metadata:    meta,
	}
	if err != nil {
		sess.Friction = nil
	}
	return sess, err
}

// summarizeOpenCode derives search metadata and one usage record per
// metered response, including tool-only and summary messages.
func summarizeOpenCode(sf opencoderead.Session) openCodeTranscript {
	stats := cass.SessionStats{ToolBreakdown: map[string]int{}}
	var usage []cass.UsageEvent
	meta := map[string]any{}
	var messages []cass.Message
	var skills skillSet
	var model, provider, mode, agent string
	var history []string
	var cost float64
	var last time.Time

	for _, rec := range sf.Messages {
		if rec.Inherited {
			continue
		}
		parts := rec.Parts
		content, toolNames := openCodeMessageContent(rec, parts)
		created := unixMillis(rec.Time.Created)
		if !created.IsZero() {
			last = created
		}
		recModel, recProvider := openCodeModelProvider(rec)
		if strings.TrimSpace(content) != "" {
			var responseModel string
			if rec.Role == "assistant" {
				responseModel = openCodeModelID(recModel, recProvider)
			}
			messages = append(messages, cass.Message{
				Model:     responseModel,
				ID:        rec.ID,
				Role:      rec.Role,
				Content:   strings.TrimSpace(content),
				CreatedAt: created,
			})
		}
		if rec.Role == "user" {
			stats.Turns++
		}
		for _, name := range toolNames {
			stats.ToolCalls++
			stats.ToolBreakdown[name]++
			countOpenCodeTool(name, &stats)
		}
		for _, part := range parts {
			if part.Type == "tool" && part.Tool != "" {
				skills.addToolUse(part.Tool, part.State["input"], created)
			}
		}
		if t := rec.Tokens; t != nil {
			stats.InputTokens += t.Input
			stats.OutputTokensSnapshot += rec.CompletionTokens
			stats.CacheReads += t.Cache.Read
			stats.CacheCreationInputTokens += t.Cache.Write
		}
		if rec.Role == "assistant" && recModel != "" && string(rec.Summary) != "true" &&
			(len(rec.Error) == 0 || string(rec.Error) == "null") {
			if model != recModel || provider != recProvider {
				model, provider = recModel, recProvider
				history = append(history, openCodeModelID(model, provider))
			}
		}
		if id := openCodeModelID(recModel, recProvider); (rec.Role == "assistant" || rec.Type == "compaction") && rec.Tokens != nil {
			usage = append(usage, cass.UsageEvent{Record: ccusage.Record{
				SessionID:   sf.ID,
				RequestID:   rec.ID,
				Agent:       "opencode",
				Time:        created.UTC(),
				Model:       id,
				Vendor:      ccusage.Vendor(id),
				CWD:         rec.Path.CWD,
				IsSidechain: sf.ParentID != "",
				Input:       rec.Tokens.Input,
				CacheRead:   rec.Tokens.Cache.Read,
				CacheCreate: rec.Tokens.Cache.Write,
				Output:      rec.CompletionTokens,
			}})
		}
		cost += rec.Cost
		if rec.Mode != "" {
			mode = rec.Mode
		}
		if rec.Agent != "" {
			agent = rec.Agent
		}
	}
	if model != "" {
		meta["model"] = model
		meta["model_history"] = history
	}
	if provider != "" {
		meta["provider"] = provider
	}
	if mode != "" {
		meta["mode"] = mode
	}
	if agent != "" {
		meta["opencode_agent"] = agent
	}
	if cost != 0 {
		meta["cost"] = cost
	}
	if !last.IsZero() && len(messages) > 0 && messages[len(messages)-1].CreatedAt.IsZero() {
		messages[len(messages)-1].CreatedAt = last
	}
	stats.Sparkline = openCodeSparkline(messages)
	return openCodeTranscript{
		messages: messages,
		stats:    stats,
		usage:    usage,
		meta:     meta,
		skills:   skills.list("opencode"),
	}
}

// openCodeTranscript is derived from one session.
type openCodeTranscript struct {
	messages []cass.Message
	stats    cass.SessionStats
	usage    []cass.UsageEvent
	meta     map[string]any
	skills   []cass.SkillUse
}

// openCodeModelID renders opencode's split model id as one "provider/model"
// string, the form the vendor split reads. opencode routes several vendors
// through one provider, so the provider alone does not name the vendor and the
// model alone does not always either.
func openCodeModelID(model, provider string) string {
	switch {
	case model == "":
		return ""
	case provider == "", strings.Contains(model, "/"):
		return model
	}
	return provider + "/" + model
}

func openCodeMessageContent(msg opencoderead.Message, parts []opencoderead.Part) (string, []string) {
	var text strings.Builder
	var tools []string
	var summary struct{ Title string }
	if json.Unmarshal(msg.Summary, &summary) == nil {
		text.WriteString(summary.Title)
	}
	for _, part := range parts {
		switch part.Type {
		case "text":
			if part.Text != "" {
				if text.Len() > 0 {
					text.WriteString("\n")
				}
				text.WriteString(part.Text)
			}
		case "tool":
			if part.Tool != "" {
				tools = append(tools, part.Tool)
			}
		}
	}
	return text.String(), tools
}

func openCodeModelProvider(msg opencoderead.Message) (model, provider string) {
	model, provider = msg.ModelID, msg.ProviderID
	if model == "" {
		model = msg.Model.ModelID
	}
	if provider == "" {
		provider = msg.Model.ProviderID
	}
	return model, provider
}

func countOpenCodeTool(name string, stats *cass.SessionStats) {
	switch strings.ToLower(name) {
	case "read":
		stats.FilesRead++
	case "write":
		stats.FilesWritten++
	case "edit":
		stats.FilesEdited++
	case "bash":
		// Command contents are in a generic JSON object; keep the tool count
		// authoritative and leave command-specific it2 stats to JSONL readers.
	case "task":
		stats.SubagentSpawns++
		stats.TeamMembersSpawned++
	case "todowrite", "todoread":
		stats.TaskUpdates++
		stats.WorkflowTaskOps++
	}
}

func titleFromMessages(messages []cass.Message) string {
	for _, m := range messages {
		if m.Role != "user" {
			continue
		}
		for _, line := range strings.Split(m.Content, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if len(line) > 80 {
				line = line[:77] + "..."
			}
			return line
		}
	}
	return ""
}

func openCodeSparkline(messages []cass.Message) string {
	if len(messages) == 0 {
		return ""
	}
	var entries []timestamped
	for _, msg := range messages {
		entries = append(entries, timestamped{Timestamp: msg.CreatedAt})
	}
	return buildSparklineFromTimes(entries)
}

type timestamped struct {
	Timestamp time.Time
}

func buildSparklineFromTimes(entries []timestamped) string {
	if len(entries) == 0 {
		return ""
	}
	first := entries[0].Timestamp
	last := entries[len(entries)-1].Timestamp
	if first.IsZero() || last.IsZero() || !last.After(first) {
		return ""
	}
	const buckets = 8
	counts := make([]int, buckets)
	duration := last.Sub(first)
	for _, e := range entries {
		if e.Timestamp.IsZero() {
			continue
		}
		idx := int(e.Timestamp.Sub(first) * buckets / duration)
		if idx >= buckets {
			idx = buckets - 1
		}
		if idx < 0 {
			idx = 0
		}
		counts[idx]++
	}
	blocks := []rune("▁▂▃▄▅▆▇█")
	max := 0
	for _, n := range counts {
		if n > max {
			max = n
		}
	}
	if max == 0 {
		return ""
	}
	var out strings.Builder
	for _, n := range counts {
		if n == 0 {
			out.WriteRune(blocks[0])
			continue
		}
		out.WriteRune(blocks[(n*(len(blocks)-1))/max])
	}
	return out.String()
}

func unixMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.Unix(ms/1000, (ms%1000)*int64(time.Millisecond)).UTC()
}

func (c *OpenCode) root() (string, error) {
	if c.Root != "" {
		return c.Root, nil
	}
	home, err := ccpaths.OpenCodeHome()
	if err != nil {
		return "", err
	}
	return home, nil
}

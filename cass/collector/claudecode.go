package collector

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccgit"
	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/ccusage"
)

// ClaudeCode collects sessions from Claude Code's JSONL session files.
type ClaudeCode struct {
	// Root overrides the default ~/.claude/projects directory.
	Root string
}

// Name returns the agent slug "claude-code".
func (c *ClaudeCode) Name() string { return "claude-code" }

// Detect reports whether Claude Code session data is present on the system.
func (c *ClaudeCode) Detect(ctx context.Context) (*cass.DetectionResult, error) {
	root, err := c.root()
	if err != nil {
		return &cass.DetectionResult{Agent: c.Name()}, nil
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return &cass.DetectionResult{Agent: c.Name()}, nil
	}
	return &cass.DetectionResult{
		Agent: c.Name(),
		Found: true,
		Paths: []string{root},
	}, nil
}

// Scan walks Claude Code session paths and sends decoded sessions to out.
// It closes out when scanning completes.
func (c *ClaudeCode) Scan(ctx context.Context, config cass.ScanConfig, out chan<- cass.Session) error {
	defer close(out)

	paths := config.Paths
	if len(paths) == 0 {
		root, err := c.root()
		if err != nil {
			return err
		}
		paths = []string{root}
	}

	for _, root := range paths {
		if err := c.scanDir(ctx, root, config, out); err != nil {
			return err
		}
	}
	return nil
}

func (c *ClaudeCode) scanDir(ctx context.Context, root string, config cass.ScanConfig, out chan<- cass.Session) error {
	return filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Skip subagents/ directories during the Walk: subagent entries are
		// merged into their parent session by parseSession instead of being
		// emitted as separate sessions (they share the parent's sessionId).
		// The SkipDir prune is the fast path for a full root scan.
		if info.IsDir() && info.Name() == "subagents" {
			return filepath.SkipDir
		}
		if info.IsDir() && info.Name() == "memory" {
			r, p := c.MemoryScope(path)
			abs, err := filepath.Abs(path)
			if err == nil && p != "" && abs == filepath.Join(r, p, "memory") {
				return filepath.SkipDir
			}
		}
		if !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		// Belt-and-suspenders for the incremental path: IndexPaths can root the
		// walk *inside* a subagents/ tree (e.g. a changed workflow-agent file),
		// where the SkipDir prune above never fires. Any file under a subagents
		// segment is a transcript folded into its parent, never its own session.
		if underSubagents(path) {
			return nil
		}
		if !config.Since.IsZero() && info.ModTime().Before(config.Since) {
			return nil
		}
		if config.Project != "" {
			rel, _ := filepath.Rel(root, path)
			if !strings.Contains(strings.ToLower(rel), strings.ToLower(config.Project)) {
				return nil
			}
		}

		session, err := c.parseSession(ctx, config, path)
		if err != nil {
			return nil // skip unparseable files
		}

		select {
		case out <- session:
		case <-ctx.Done():
			return ctx.Err()
		}
		return nil
	})
}

func (c *ClaudeCode) parseSession(ctx context.Context, config cass.ScanConfig, path string) (cass.Session, error) {
	tr, err := readTranscript(ctx, config, c.Name(), path)
	if err != nil {
		return cass.Session{}, err
	}
	entries, err := tr.indexedEntries()
	if err != nil {
		return cass.Session{}, err
	}
	parentEntries := entries[:len(tr.parent)]

	sum := cc.Summarize(path, entries)
	if sum.CWD != "" {
		if git, err := ccgit.ResolveGitContext(sum.CWD); err == nil {
			sum.GitContext = git
		}
	}

	// Build normalized messages.
	var messages []cass.Message
	for _, e := range entries {
		if e.Message == nil || e.Type == "api-request-blob" {
			continue
		}
		text := e.Message.TextContent()
		if text == "" {
			continue
		}
		msg := cass.Message{
			ID:        e.UUID,
			Role:      e.Message.Role,
			Model:     e.Message.Model,
			Content:   text,
			CreatedAt: e.Timestamp,
		}
		messages = append(messages, msg)
	}

	// Derive workspace from the encoded project path.
	workspace := workspaceFromPath(path)

	// Generate a stable ID from source path.
	id := sessionID(path)

	// Extract inter-session communication links and stats.
	links := ExtractLinks(entries)
	artifacts := ExtractArtifacts(entries)
	stats := ExtractStats(tr.entries)
	skills := ExtractSkills(entries, "claude-code")
	goals := ExtractClaudeGoals(entries)
	workflows := ExtractWorkflows(path, parentEntries)
	for _, w := range workflows {
		stats.WorkflowAgentRuns += w.AgentCount
	}

	// Extract team links (native Claude Code agent teams).
	teamLinks := ExtractTeamLinks(entries)
	links = append(links, teamLinks...)

	// Build metadata.
	meta := map[string]any{}
	if sum.GitBranch != "" {
		meta["git_branch"] = sum.GitBranch
	}
	if sum.Model != "" {
		meta["model"] = sum.Model
		meta["model_history"] = sum.ModelHistory
	}
	if sum.Version != "" {
		meta["version"] = sum.Version
	}
	if tr.nativeID != "" {
		meta["claude_session"] = tr.nativeID
	}
	if len(links) > 0 {
		meta["session_links"] = links
	}

	// Try to extract the iTerm2 session ID from tool results.
	itermSID := extractItermSessionID(entries)
	if itermSID != "" {
		meta["iterm_session"] = itermSID
	}

	// Classify team role from JSONL data.
	teamName, agentName, isTeamLead := ClassifyTeamRole(entries)

	root, project := c.MemoryScope(path)
	if root == "" {
		root, _ = c.MemoryScope("")
	}
	var memoryProject string
	if project != "" {
		memoryProject = filepath.Join(root, project)
	}
	session := cass.Session{
		ID:            id,
		NativeID:      tr.nativeID,
		Agent:         "claude-code",
		Title:         titleFromSummaryAndWorkflows(sum, workflows),
		Workspace:     workspace,
		GitCommonDir:  sum.GitCommonDir,
		Branch:        sum.Branch,
		SourcePath:    path,
		StartedAt:     sum.FirstTime,
		EndedAt:       sum.LastTime,
		Messages:      messages,
		Skills:        skills,
		Goals:         goals,
		Stats:         stats,
		Friction:      tr.friction,
		Decisions:     tr.decisions(path),
		MemoryProject: memoryProject,
		MemoryReads:   tr.memoryReads(root),
		Usage:         cass.UsageEvents(ccusage.FromEntries(c.Name(), tr.entries)),
		Metadata:      meta,
		Workflows:     workflows,
		Artifacts:     artifacts,
		TeamName:      teamName,
		AgentName:     agentName,
		IsTeamLead:    isTeamLead,
	}
	session.Subagents = extractSubagentRuns(ctx, path, parentEntries, session)
	return session, nil
}

func (c *ClaudeCode) root() (string, error) {
	if c.Root != "" {
		return c.Root, nil
	}
	ch, err := ccpaths.ClaudeHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(ch, "projects"), nil
}

// MemoryScope returns the projects root and encoded project containing path.
// At the projects root, project is empty. An empty path selects the configured
// root. An unrelated path returns two empty strings.
func (c *ClaudeCode) MemoryScope(path string) (root, project string) {
	root, err := c.root()
	if err != nil {
		return "", ""
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", ""
	}
	if path == "" {
		return root, ""
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return "", ""
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) {
		// A targeted import can point at a copy of another Claude home.
		for dir := path; ; dir = filepath.Dir(dir) {
			if filepath.Base(dir) == "projects" && filepath.Base(filepath.Dir(dir)) == ".claude" {
				root = dir
				rel, _ = filepath.Rel(root, path)
				break
			}
			if dir == filepath.Dir(dir) {
				return "", ""
			}
		}
	}
	if rel == "." {
		return root, ""
	}
	project, _, _ = strings.Cut(filepath.ToSlash(rel), "/")
	return root, project
}

// decisions keeps tool-use IDs local to one source file and records the
// relative filename needed to reopen a folded subagent's entry.
func (tr *transcript) decisions(path string) []cass.Decision {
	out := ExtractDecisions(tr.parent)
	dir := strings.TrimSuffix(path, ".jsonl")
	for _, part := range tr.parts[1:] {
		source, err := filepath.Rel(dir, part.path)
		if err != nil || !filepath.IsLocal(source) {
			continue
		}
		rows := ExtractDecisions(tr.entries[part.start:part.end])
		for j := range rows {
			rows[j].Sidechain = filepath.ToSlash(source)
		}
		out = append(out, rows...)
	}
	return out
}

// memoryReads counts calls separately in each transcript. Sibling agents may
// reuse a tool-use ID even when both read the same file.
func (tr *transcript) memoryReads(root string) []cass.MemoryRead {
	if root == "" {
		return nil
	}
	var reads []cass.MemoryRead
	for _, part := range tr.parts {
		reads = append(reads, ExtractMemoryReads(tr.entries[part.start:part.end], root)...)
	}
	return reads
}

func sessionID(path string) string {
	h := sha256.Sum256([]byte(path))
	return fmt.Sprintf("%x", h[:16])
}

// underSubagents reports whether path lies under a "subagents" path segment.
// Workflow-agent and plain-subagent transcripts live there; they are folded
// into their parent session and must never be emitted as standalone sessions.
// Segment-aware (not a substring match) so a project literally named e.g.
// "my-subagents-tool" is unaffected, and robust to the walk root being below
// subagents/ (as IndexPaths roots it when a workflow-agent file changes).
func underSubagents(path string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(path), "/") {
		if seg == "subagents" {
			return true
		}
	}
	return false
}

func titleFromSummary(s cc.SessionSummary) string {
	if s.CustomTitle != "" {
		return s.CustomTitle
	}
	if s.FirstPrompt != "" {
		return truncateTitle(cleanGeneratedTitle(s.FirstPrompt))
	}
	return filepath.Base(s.File)
}

func titleFromSummaryAndWorkflows(s cc.SessionSummary, workflows []cass.WorkflowRun) string {
	if s.CustomTitle != "" || !bareCommandPrompt(s.FirstPrompt) || len(workflows) == 0 {
		return titleFromSummary(s)
	}
	if title := WorkflowSessionTitle(workflows); title != "" {
		return title
	}
	return titleFromSummary(s)
}

// WorkflowSessionTitle returns a compact title for a session whose primary
// user-visible work was one or more native workflow runs.
func WorkflowSessionTitle(workflows []cass.WorkflowRun) string {
	if len(workflows) == 0 {
		return ""
	}
	name := workflowTitle(workflows[0])
	if len(workflows) == 1 {
		return truncateTitle(name)
	}
	if name != "" {
		return truncateTitle(fmt.Sprintf("%d workflows: %s", len(workflows), name))
	}
	return fmt.Sprintf("%d workflows", len(workflows))
}

func workflowTitle(w cass.WorkflowRun) string {
	for _, s := range []string{w.Name, w.Description, w.Summary, w.RunID} {
		if s = compactTitleText(s); s != "" {
			return s
		}
	}
	return ""
}

var (
	commandNameTitleRE    = regexp.MustCompile(`(?is)<command-name>(.*?)</command-name>`)
	commandMessageTitleRE = regexp.MustCompile(`(?is)<command-message>(.*?)</command-message>`)
	commandArgsTitleRE    = regexp.MustCompile(`(?is)<command-args>(.*?)</command-args>`)
	goalObjectiveTitleRE  = regexp.MustCompile(`(?is)<goal_context>.*?<objective>(.*?)</objective>.*?</goal_context>`)
	untrustedObjectiveRE  = regexp.MustCompile(`(?is)<untrusted_objective>\s*(.*?)\s*</untrusted_objective>`)
	goalContextTitleRE    = regexp.MustCompile(`(?i)</?goal_context>`)
	imageTagTitleRE       = regexp.MustCompile(`(?i)<image[^>]*>`)
	imagePayloadTitleRE   = regexp.MustCompile(`(?i)\binput_image\s+data:image/\S+`)
	xmlTagTitleRE         = regexp.MustCompile(`(?i)</?[a-z][^>]*>`)
)

func cleanGeneratedTitle(title string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		return ""
	}
	if m := commandMessageTitleRE.FindStringSubmatch(title); len(m) == 2 && compactTitleText(m[1]) != "" {
		return compactTitleText(m[1])
	}
	if m := commandNameTitleRE.FindStringSubmatch(title); len(m) == 2 && compactTitleText(m[1]) != "" {
		return compactTitleText(m[1])
	}
	if m := goalObjectiveTitleRE.FindStringSubmatch(title); len(m) == 2 && compactTitleText(m[1]) != "" {
		return "goal: " + compactTitleText(m[1])
	}
	if m := untrustedObjectiveRE.FindStringSubmatch(title); len(m) == 2 && compactTitleText(m[1]) != "" {
		return "goal: " + compactTitleText(m[1])
	}

	hadImage := imageTagTitleRE.MatchString(title) || imagePayloadTitleRE.MatchString(title)
	title = imageTagTitleRE.ReplaceAllString(title, " ")
	title = imagePayloadTitleRE.ReplaceAllString(title, " ")
	title = goalContextTitleRE.ReplaceAllString(title, " ")
	title = xmlTagTitleRE.ReplaceAllString(title, " ")
	title = strings.Join(strings.Fields(title), " ")
	if title == "" && hadImage {
		return "image input"
	}
	return title
}

func bareCommandPrompt(title string) bool {
	if len(commandNameTitleRE.FindStringSubmatch(title)) != 2 {
		return false
	}
	if m := commandArgsTitleRE.FindStringSubmatch(title); len(m) == 2 && compactTitleText(m[1]) != "" {
		return false
	}
	rest := commandNameTitleRE.ReplaceAllString(title, " ")
	rest = commandMessageTitleRE.ReplaceAllString(rest, " ")
	rest = commandArgsTitleRE.ReplaceAllString(rest, " ")
	return compactTitleText(rest) == ""
}

func compactTitleText(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func truncateTitle(title string) string {
	if len(title) > 80 {
		title = indexText(title)
	}
	if len(title) > 80 {
		return title[:80] + "..."
	}
	return title
}

// workspaceFromPath extracts the original workspace path from the encoded
// Claude Code project directory name (e.g. "-Volumes-example-go-src-..." -> "/Volumes/example/go/src/...").
//
// Claude Code encodes paths by replacing "/" with "-". This is ambiguous when
// directory names contain literal dashes (e.g. "chrome-to-har"). We resolve
// the ambiguity by checking the filesystem: at each dash, we try treating it
// as a path separator first (most dashes are separators); if that directory
// exists we commit to it, otherwise we keep the dash as literal and continue.
func workspaceFromPath(sessionPath string) string {
	// Session files live under ~/.claude/projects/<encoded-path>/...
	dir := filepath.Dir(sessionPath)
	for {
		parent := filepath.Dir(dir)
		if filepath.Base(parent) == "projects" {
			break
		}
		if parent == dir {
			return ""
		}
		dir = parent
	}
	encoded := filepath.Base(dir)
	if encoded == "" || encoded == "." {
		return ""
	}
	return decodePath(encoded)
}

// decodePath reconstructs the original filesystem path from an encoded
// Claude Code project directory name. Claude Code encodes paths by
// replacing both "/" and "." with "-", so each dash is ambiguous.
// We resolve by checking the filesystem, using backtracking to handle
// multi-dash directory names like "chrome-to-har" and dotted names
// like "github.com".
func decodePath(encoded string) string {
	var prefix string
	if strings.HasPrefix(encoded, "-") {
		prefix = "/"
		encoded = encoded[1:]
	}

	segments := strings.Split(encoded, "-")
	if len(segments) == 0 {
		return prefix
	}

	if result, ok := decodeSegments(prefix+segments[0], segments[1:]); ok {
		return result
	}
	// Fallback: simple "/" replacement.
	return prefix + strings.Join(segments, "/")
}

// decodeSegments tries all possible decodings of dash-separated segments
// by checking the filesystem. Returns the decoded path and whether it
// (or a prefix of it) exists on disk.
func decodeSegments(current string, remaining []string) (string, bool) {
	return ccpaths.DecodeSegments(current, remaining)
}

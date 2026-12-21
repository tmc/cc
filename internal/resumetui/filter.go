package resumetui

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var canonicalPathCache sync.Map

// canonicalPath resolves symlinks once per path (cached) so symlinked roots
// such as ~/go/src -> /Volumes/.../go/src match reliably in scope filters.
func canonicalPath(p string) string {
	if p == "" {
		return ""
	}
	clean := filepath.Clean(p)
	if v, ok := canonicalPathCache.Load(clean); ok {
		return v.(string)
	}
	resolved := clean
	if real, err := filepath.EvalSymlinks(clean); err == nil && real != "" {
		resolved = filepath.Clean(real)
	}
	canonicalPathCache.Store(clean, resolved)
	return resolved
}

// ParsedQuery is the structured breakdown of the search bar text.
type ParsedQuery struct {
	Raw          string
	FreeText     string
	Terms        []string
	Harness      string
	Since        *time.Duration // nil if not specified inline
	Branch       string
	Dir          string
	Wrote        string
	Has          string
	Cmd          string
	Result       string
	RunningOnly  bool
	Subagents    bool
	NamedOnly    bool
	NeedsYouOnly bool
}

// HasDeepOperators reports whether the query contains content operators that
// require Tier-2 deep search (wrote:, has:, cmd:, res:).
func (p ParsedQuery) HasDeepOperators() bool {
	return p.Wrote != "" || p.Has != "" || p.Cmd != "" || p.Result != ""
}

// ParseQuery parses inline filter tokens (h:, since:, branch:, dir:, wrote:,
// has:, cmd:, res:, is:running, is:sub, is:named, is:needs-you) and leaves the
// remaining tokens as FreeText / Terms.
func ParseQuery(raw string) ParsedQuery {
	pq := ParsedQuery{Raw: raw}
	fields := splitQueryFields(raw)
	var free []string
	for _, tok := range fields {
		low := strings.ToLower(tok)
		if key, val, ok := strings.Cut(tok, ":"); ok && val != "" {
			switch strings.ToLower(key) {
			case "h", "harness":
				pq.Harness = normalizeHarnessAlias(val)
				continue
			case "since":
				if d, ok := ParseSinceToken(val); ok {
					pq.Since = &d
					continue
				}
			case "branch", "b":
				pq.Branch = val
				continue
			case "dir", "d":
				pq.Dir = val
				continue
			case "wrote", "w":
				pq.Wrote = val
				continue
			case "has":
				pq.Has = val
				continue
			case "cmd":
				pq.Cmd = val
				continue
			case "res", "result":
				pq.Result = val
				continue
			case "is":
				switch strings.ToLower(val) {
				case "running", "run", "live":
					pq.RunningOnly = true
					continue
				case "sub", "subagent", "subagents", "swarm":
					pq.Subagents = true
					continue
				case "named":
					pq.NamedOnly = true
					continue
				case "needs-you", "needsyou", "attention":
					pq.NeedsYouOnly = true
					continue
				}
			}
		}
		if low == "+sub" {
			pq.Subagents = true
			continue
		}
		free = append(free, tok)
	}
	pq.FreeText = strings.Join(free, " ")
	for _, f := range free {
		if f != "" {
			pq.Terms = append(pq.Terms, strings.ToLower(f))
		}
	}
	return pq
}

// splitQueryFields splits s on whitespace while keeping quoted phrases together.
func splitQueryFields(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == ' ' || c == '\t' || c == '\n' {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func normalizeHarnessAlias(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "cc", "claude":
		return "claude"
	case "cx", "codex":
		return "codex"
	case "ag", "agy", "antigravity":
		return "antigravity"
	case "oc", "opencode":
		return "opencode"
	case "gm", "gemini":
		return "gemini"
	case "pi":
		return "pi"
	case "nc", "nac":
		return "nac"
	case "gk", "grok":
		return "grok"
	default:
		return strings.ToLower(strings.TrimSpace(v))
	}
}

// ParseSinceToken parses duration strings like "24h", "7d", "30d", "2w", "all".
func ParseSinceToken(s string) (time.Duration, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || s == "all" || s == "0" {
		return 0, true
	}
	if strings.HasSuffix(s, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err == nil && n > 0 {
			return time.Duration(n) * 24 * time.Hour, true
		}
		return 0, false
	}
	if strings.HasSuffix(s, "w") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "w"))
		if err == nil && n > 0 {
			return time.Duration(n) * 7 * 24 * time.Hour, true
		}
		return 0, false
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, false
	}
	return d, true
}

// FormatSince returns a compact label for a duration window (e.g. "24h", "7d", "all").
func FormatSince(d time.Duration) string {
	if d <= 0 {
		return "all"
	}
	if d%(24*time.Hour) == 0 {
		days := int(d / (24 * time.Hour))
		if days == 1 {
			return "24h"
		}
		return fmt.Sprintf("%dd", days)
	}
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return d.String()
}

// FilterState holds all active filter parameters used by BuildRows.
type FilterState struct {
	Now               time.Time
	Query             ParsedQuery
	Normalized        NormalizedQuery
	AllRepos          bool
	CurrentDir        string
	CurrentGitCommon  string
	CurrentBranchOnly bool
	CurrentBranch     string
	ExplicitDir       string
	Since             time.Duration // 0 means all history
	Harness           string
	RunningOnly       bool
	IncludeSubagents  bool
	NamedOnly         bool
	NeedsYouOnly      bool
	GrepActive        bool
	DeepHits          map[string]DeepSearchHit
	DeepPending       bool
	Running           map[string]RunningInfo
	Sparklines        map[string]string
}

// EffectiveSince returns the active time window (inline since: overrides chip).
func (f FilterState) EffectiveSince() time.Duration {
	if f.Query.Since != nil {
		return *f.Query.Since
	}
	return f.Since
}

// EffectiveHarness returns the active harness filter (inline h: overrides chip).
func (f FilterState) EffectiveHarness() string {
	if f.Query.Harness != "" {
		return f.Query.Harness
	}
	return f.Harness
}

// EffectiveSubagents reports whether subagents/swarm workers should be included.
func (f FilterState) EffectiveSubagents() bool {
	return f.IncludeSubagents || f.Query.Subagents
}

// EffectiveRunningOnly reports whether only running sessions should be shown.
func (f FilterState) EffectiveRunningOnly() bool {
	return f.RunningOnly || f.Query.RunningOnly
}

// ListRow is a single display row in the session list pane.
type ListRow struct {
	IsGroupHeader bool
	GroupKey      string
	GroupLabel    string
	GroupCount    int

	Session     *Session
	Depth       int
	TreePrefix  string
	HasChildren bool
	Collapsed   bool

	MatchScore  int
	Occurrences int
	Sparkline   string
}

// BuildRows filters, sorts, and structures sessions into display rows.
func BuildRows(sessions []Session, fs FilterState, view ViewMode, sortMode SortMode, collapsed map[string]bool) []ListRow {
	now := fs.Now
	if now.IsZero() {
		now = time.Now()
	}
	since := fs.EffectiveSince()
	var cutoff time.Time
	if since > 0 {
		cutoff = now.Add(-since)
	}
	harness := fs.EffectiveHarness()
	includeSub := fs.EffectiveSubagents()
	if view == ViewTree {
		includeSub = true
	}
	runningOnly := fs.EffectiveRunningOnly()
	namedOnly := fs.NamedOnly || fs.Query.NamedOnly
	needsYouOnly := fs.NeedsYouOnly || fs.Query.NeedsYouOnly

	// Determine effective free-text query (normalized ID takes precedence if rewritten).
	normQuery := strings.TrimSpace(fs.Normalized.Query)
	if normQuery == "" {
		normQuery = strings.TrimSpace(fs.Query.FreeText)
	}
	terms := fs.Query.Terms
	if fs.Normalized.IsIDResolution && normQuery != "" {
		terms = []string{strings.ToLower(normQuery)}
	}

	requireDeep := (fs.GrepActive && normQuery != "") || fs.Query.HasDeepOperators()

	matched := make([]scoredEntry, 0, len(sessions))

	for i := range sessions {
		s := &sessions[i]
		if !cutoff.IsZero() && !s.Modified.IsZero() && s.Modified.Before(cutoff) {
			continue
		}
		if harness != "" && !strings.EqualFold(s.Harness, harness) {
			continue
		}
		if !includeSub && s.IsSubagent {
			continue
		}
		if runningOnly {
			if info, ok := fs.Running[s.FullPath]; !ok || len(info.PIDs) == 0 {
				continue
			}
		}
		if namedOnly && strings.TrimSpace(s.Title) == "" {
			continue
		}
		if needsYouOnly && !s.NeedsYou {
			continue
		}
		if !matchesScope(s, fs) {
			continue
		}
		if fs.CurrentBranchOnly && fs.CurrentBranch != "" && !strings.EqualFold(s.GitBranch, fs.CurrentBranch) {
			continue
		}
		if fs.Query.Branch != "" && !containsFold(s.GitBranch, fs.Query.Branch) {
			continue
		}
		if fs.Query.Dir != "" && !containsFold(s.ProjectPath, fs.Query.Dir) {
			continue
		}

		var hit DeepSearchHit
		hasDeepHit := false
		if fs.DeepHits != nil {
			hit, hasDeepHit = fs.DeepHits[s.FullPath]
		}

		exact := isExactSession(normQuery, s)
		metaScore := 0
		metaOK := true
		if len(terms) > 0 {
			metaScore, metaOK = matchMetadata(s, terms)
		}

		if requireDeep {
			// When deep search is active and has returned results, require a deep hit
			// (unless exact ID matched or deep search is still pending, in which case
			// keep instant metadata matches visible so typing never flashes blank).
			if fs.DeepHits != nil {
				if !hasDeepHit && !exact {
					continue
				}
			} else if !metaOK && !exact {
				continue
			}
		} else if len(terms) > 0 && !metaOK && !exact {
			continue
		}

		spark := hit.Sparkline
		if spark == "" && fs.Sparklines != nil {
			spark = fs.Sparklines[s.FullPath]
		}
		matched = append(matched, scoredEntry{
			idx:         i,
			score:       metaScore,
			exact:       exact,
			occurrences: hit.Occurrences,
			sparkline:   spark,
		})
	}

	sort.SliceStable(matched, func(a, b int) bool {
		sa, sb := &sessions[matched[a].idx], &sessions[matched[b].idx]
		switch sortMode {
		case SortSize:
			if sa.SizeBytes != sb.SizeBytes {
				return sa.SizeBytes > sb.SizeBytes
			}
			if sa.MessageCount != sb.MessageCount {
				return sa.MessageCount > sb.MessageCount
			}
			return sa.Modified.After(sb.Modified)
		case SortRelevance:
			if matched[a].exact != matched[b].exact {
				return matched[a].exact
			}
			if matched[a].occurrences != matched[b].occurrences {
				return matched[a].occurrences > matched[b].occurrences
			}
			if matched[a].score != matched[b].score {
				return matched[a].score > matched[b].score
			}
			if fs.CurrentGitCommon != "" {
				ia := sa.GitCommonDir == fs.CurrentGitCommon
				ib := sb.GitCommonDir == fs.CurrentGitCommon
				if ia != ib {
					return ia
				}
			}
			return sa.Modified.After(sb.Modified)
		default: // SortRecency
			if !sa.Modified.Equal(sb.Modified) {
				return sa.Modified.After(sb.Modified)
			}
			return sa.FullPath < sb.FullPath
		}
	})

	switch view {
	case ViewTree:
		return buildTreeRows(sessions, matched, collapsed)
	case ViewRepoGroup:
		return buildRepoGroupRows(sessions, matched, collapsed)
	default:
		rows := make([]ListRow, len(matched))
		for i, m := range matched {
			rows[i] = ListRow{
				Session:     &sessions[m.idx],
				MatchScore:  m.score,
				Occurrences: m.occurrences,
				Sparkline:   m.sparkline,
			}
		}
		return rows
	}
}

type scoredEntry struct {
	idx         int
	score       int
	exact       bool
	occurrences int
	sparkline   string
}

func buildTreeRows(sessions []Session, matched []scoredEntry, collapsed map[string]bool) []ListRow {
	// Index matched sessions by normalized ID (both raw ID and stripped "ag-" prefix).
	byID := make(map[string]int, len(matched))
	for pos, m := range matched {
		s := &sessions[m.idx]
		if s.ID != "" {
			byID[s.ID] = pos
			if trimmed, ok := strings.CutPrefix(s.ID, "ag-"); ok {
				byID[trimmed] = pos
			}
		}
	}

	children := make(map[int][]int)
	isChild := make([]bool, len(matched))
	for pos, m := range matched {
		s := &sessions[m.idx]
		if s.ParentID == "" {
			continue
		}
		parentPos, ok := byID[s.ParentID]
		if !ok {
			if trimmed, cut := strings.CutPrefix(s.ParentID, "ag-"); cut {
				parentPos, ok = byID[trimmed]
			}
		}
		if ok && parentPos != pos {
			children[parentPos] = append(children[parentPos], pos)
			isChild[pos] = true
		}
	}

	var rows []ListRow
	for pos, m := range matched {
		if isChild[pos] {
			continue
		}
		s := &sessions[m.idx]
		kids := children[pos]
		key := "tree:" + s.FullPath
		isCollapsed := collapsed[key]
		prefix := ""
		if len(kids) > 0 {
			if isCollapsed {
				prefix = "▸ "
			} else {
				prefix = "▾ "
			}
		}
		rows = append(rows, ListRow{
			GroupKey:    key,
			Session:     s,
			Depth:       0,
			TreePrefix:  prefix,
			HasChildren: len(kids) > 0,
			Collapsed:   isCollapsed,
			MatchScore:  m.score,
			Occurrences: m.occurrences,
			Sparkline:   m.sparkline,
		})
		if !isCollapsed {
			for ki, kpos := range kids {
				km := matched[kpos]
				branch := "├─ "
				if ki == len(kids)-1 {
					branch = "└─ "
				}
				rows = append(rows, ListRow{
					Session:     &sessions[km.idx],
					Depth:       1,
					TreePrefix:  branch,
					MatchScore:  km.score,
					Occurrences: km.occurrences,
					Sparkline:   km.sparkline,
				})
			}
		}
	}
	return rows
}

func buildRepoGroupRows(sessions []Session, matched []scoredEntry, collapsed map[string]bool) []ListRow {
	type group struct {
		key     string
		label   string
		members []int
	}
	var order []string
	groups := make(map[string]*group)

	for pos, m := range matched {
		s := &sessions[m.idx]
		repo := ShortRepoName(s.ProjectPath)
		if repo == "" {
			repo = "(no directory)"
		}
		label := repo
		if s.GitBranch != "" {
			label = repo + " @ " + s.GitBranch
		}
		key := "repo:" + label
		g, ok := groups[key]
		if !ok {
			g = &group{key: key, label: label}
			groups[key] = g
			order = append(order, key)
		}
		g.members = append(g.members, pos)
	}

	var rows []ListRow
	for _, key := range order {
		g := groups[key]
		isCollapsed := collapsed[key]
		rows = append(rows, ListRow{
			IsGroupHeader: true,
			GroupKey:      g.key,
			GroupLabel:    g.label,
			GroupCount:    len(g.members),
			Collapsed:     isCollapsed,
		})
		if isCollapsed {
			continue
		}
		for _, pos := range g.members {
			m := matched[pos]
			rows = append(rows, ListRow{
				Session:     &sessions[m.idx],
				Depth:       1,
				MatchScore:  m.score,
				Occurrences: m.occurrences,
				Sparkline:   m.sparkline,
			})
		}
	}
	return rows
}

func matchesScope(s *Session, fs FilterState) bool {
	if fs.ExplicitDir != "" {
		return sameOrSubdir(s.ProjectPath, fs.ExplicitDir)
	}
	if fs.AllRepos {
		return true
	}
	if fs.CurrentGitCommon != "" && s.GitCommonDir != "" {
		if canonicalPath(s.GitCommonDir) == canonicalPath(fs.CurrentGitCommon) {
			return true
		}
	}
	if fs.CurrentDir != "" {
		return sameOrSubdir(s.ProjectPath, fs.CurrentDir)
	}
	return true
}

func sameOrSubdir(path, base string) bool {
	if path == "" || base == "" {
		return false
	}
	cp := filepath.Clean(path)
	cb := filepath.Clean(base)
	if cp == cb || strings.HasPrefix(cp, cb+string(filepath.Separator)) {
		return true
	}
	rp := canonicalPath(cp)
	rb := canonicalPath(cb)
	return rp == rb || strings.HasPrefix(rp, rb+string(filepath.Separator))
}

func isExactSession(query string, s *Session) bool {
	if query == "" {
		return false
	}
	if strings.EqualFold(query, s.ID) || strings.EqualFold(query, s.FullPath) {
		return true
	}
	if trimmed, ok := strings.CutPrefix(s.ID, "ag-"); ok && strings.EqualFold(query, trimmed) {
		return true
	}
	return false
}

func matchMetadata(s *Session, terms []string) (int, bool) {
	total := 0
	for _, term := range terms {
		best := 0
		if strings.Contains(strings.ToLower(s.Title), term) {
			best = max(best, 100)
		}
		if strings.Contains(strings.ToLower(s.Summary), term) {
			best = max(best, 80)
		}
		if strings.Contains(strings.ToLower(s.FirstPrompt), term) {
			best = max(best, 70)
		}
		if strings.Contains(strings.ToLower(s.ID), term) {
			best = max(best, 90)
		}
		if strings.Contains(strings.ToLower(s.GitBranch), term) {
			best = max(best, 60)
		}
		if strings.Contains(strings.ToLower(s.ProjectPath), term) {
			best = max(best, 50)
		}
		if strings.Contains(strings.ToLower(s.Harness), term) || strings.EqualFold(HarnessBadge(s.Harness), term) {
			best = max(best, 40)
		}
		if strings.Contains(strings.ToLower(s.SwarmRole), term) {
			best = max(best, 65)
		}
		if best == 0 {
			// Fallback: ordered fuzzy subsequence match on title + summary + prompt + repo.
			hay := strings.ToLower(s.Title + " " + s.Summary + " " + s.FirstPrompt + " " + ShortRepoName(s.ProjectPath) + " " + s.GitBranch)
			if fuzzySubsequence(hay, term) {
				best = 20
			}
		}
		if best == 0 {
			return 0, false
		}
		total += best
	}
	return total, true
}

func fuzzySubsequence(haystack, needle string) bool {
	if needle == "" {
		return true
	}
	ni := 0
	for hi := 0; hi < len(haystack) && ni < len(needle); hi++ {
		if haystack[hi] == needle[ni] {
			ni++
		}
	}
	return ni == len(needle)
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

// ShortRepoName returns the basename of a project path for compact display.
func ShortRepoName(path string) string {
	if path == "" {
		return ""
	}
	return filepath.Base(filepath.Clean(path))
}

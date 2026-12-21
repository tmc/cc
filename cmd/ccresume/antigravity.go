package main

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/antigravityread"

	_ "modernc.org/sqlite"
)

type cachedAntigravityDB struct {
	db   *sql.DB
	info os.FileInfo
}

var antigravityDBPool struct {
	mu  sync.Mutex
	dbs map[string]cachedAntigravityDB
}

// antigravityIndexDB returns a shared read-only handle to root's
// conversation_summaries.db, reusing an existing handle when the underlying
// file is unchanged.
func antigravityIndexDB(root string) (*sql.DB, error) {
	cleanRoot := filepath.Clean(root)
	dbPath := filepath.Join(cleanRoot, "conversation_summaries.db")
	info, err := os.Stat(dbPath)
	if err != nil {
		return nil, err
	}

	antigravityDBPool.mu.Lock()
	if cur, ok := antigravityDBPool.dbs[cleanRoot]; ok {
		if os.SameFile(cur.info, info) {
			antigravityDBPool.mu.Unlock()
			return cur.db, nil
		}
		_ = cur.db.Close()
		delete(antigravityDBPool.dbs, cleanRoot)
	}
	antigravityDBPool.mu.Unlock()

	db, err := openAntigravityIndex(cleanRoot)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)

	antigravityDBPool.mu.Lock()
	if antigravityDBPool.dbs == nil {
		antigravityDBPool.dbs = make(map[string]cachedAntigravityDB)
	}
	if cur, ok := antigravityDBPool.dbs[cleanRoot]; ok && os.SameFile(cur.info, info) {
		antigravityDBPool.mu.Unlock()
		_ = db.Close()
		return cur.db, nil
	}
	antigravityDBPool.dbs[cleanRoot] = cachedAntigravityDB{db: db, info: info}
	antigravityDBPool.mu.Unlock()
	return db, nil
}

// closeAntigravityDBPool closes all cached SQLite handles, e.g. before
// replacing the process via syscall.Exec.
func closeAntigravityDBPool() {
	antigravityDBPool.mu.Lock()
	defer antigravityDBPool.mu.Unlock()
	for k, v := range antigravityDBPool.dbs {
		_ = v.db.Close()
		delete(antigravityDBPool.dbs, k)
	}
}

// antigravityWorkspace reads the workspace recorded by Antigravity alongside
// brain/. The transcript may contain tool paths without recording a cwd.
func antigravityWorkspace(sessionPath, id string) string {
	root, _, ok := strings.Cut(sessionPath, string(filepath.Separator)+"brain"+string(filepath.Separator))
	if !ok || id == "" {
		return ""
	}
	db, err := antigravityIndexDB(root)
	if err != nil {
		return ""
	}
	var raw string
	err = db.QueryRow("SELECT workspace_uris FROM conversation_summaries WHERE conversation_id = ?", id).Scan(&raw)
	if err != nil {
		return ""
	}
	return antigravityWorkspaceDir(root, raw)
}

// antigravityIsSubagent reports whether an Antigravity conversation is a child
// subagent or swarm worker rather than a top-level user conversation.
func antigravityIsSubagent(sessionPath, id string) bool {
	if root, _, ok := strings.Cut(sessionPath, string(filepath.Separator)+"brain"+string(filepath.Separator)); ok && id != "" {
		if db, err := antigravityIndexDB(root); err == nil {
			var parentID string
			var depth int
			if err := db.QueryRow(
				"SELECT parent_conversation_id, nesting_depth FROM conversation_summaries WHERE conversation_id = ?",
				id,
			).Scan(&parentID, &depth); err == nil {
				return parentID != "" || depth > 0
			}
		}
	}
	if m, ok := antigravityread.SwarmMembership(antigravityread.SessionDir(sessionPath)); ok {
		return m.Role != "" && m.Role != "coordinator"
	}
	return false
}

func openAntigravityIndex(root string) (*sql.DB, error) {
	u := url.URL{
		Scheme:   "file",
		Path:     filepath.Join(root, "conversation_summaries.db"),
		RawQuery: "mode=ro&_pragma=busy_timeout(1000)",
	}
	return sql.Open("sqlite", u.String())
}

// antigravityIndexMatches searches the CLI's recorded messages, including
// conversations for which Antigravity has not exported a JSONL transcript.
func antigravityIndexMatches(brain, query string, cutoff time.Time, pathsOnly bool) ([]cc.IndexEntry, error) {
	root := filepath.Dir(brain)
	db, err := antigravityIndexDB(root)
	if os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var ftsDDL string
	err = db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'conversations_fts'`).Scan(&ftsDDL)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	lowerQuery := strings.ToLower(query)
	trimmedID := strings.TrimPrefix(lowerQuery, "ag-")

	var rows *sql.Rows
	if ftsQuery, ok := antigravityFTSPrefilter(ftsDDL, query); ok {
		// FTS5 narrows candidate rows using guaranteed interior/prefix tokens;
		// the exact instr(lower(...)) check preserves substring semantics.
		rows, err = db.Query(`
			WITH recent AS (
				SELECT conversation_id, title, workspace_uris, unixepoch(last_modified_time) AS mod
				FROM conversation_summaries
				WHERE unixepoch(last_modified_time) >= ?1
			)
			SELECT s.conversation_id, s.title, s.workspace_uris, s.mod
			FROM recent AS s
			WHERE instr(lower(s.conversation_id), ?2) > 0 OR lower(s.conversation_id) = ?3
			   OR instr(lower(s.title), ?2) > 0
			   OR s.conversation_id IN (
			       SELECT conversation_id FROM conversations_fts
			       WHERE conversations_fts MATCH ?4
			         AND conversation_id IN (SELECT conversation_id FROM recent)
			         AND (instr(lower(user_body), ?2) > 0 OR instr(lower(agent_body), ?2) > 0)
			   )
		`, cutoff.Unix(), lowerQuery, trimmedID, ftsQuery)
	} else {
		// FTS token matching cannot find a single-token fragment that starts in
		// the middle of a word, as text copied from a wrapped pane often does.
		// Still restrict conversations_fts to recent conversations before
		// scanning bodies.
		rows, err = db.Query(`
			WITH recent AS (
				SELECT conversation_id, title, workspace_uris, unixepoch(last_modified_time) AS mod
				FROM conversation_summaries
				WHERE unixepoch(last_modified_time) >= ?1
			)
			SELECT s.conversation_id, s.title, s.workspace_uris, s.mod
			FROM recent AS s
			WHERE instr(lower(s.conversation_id), ?2) > 0 OR lower(s.conversation_id) = ?3
			   OR instr(lower(s.title), ?2) > 0
			   OR s.conversation_id IN (
			       SELECT conversation_id FROM conversations_fts
			       WHERE conversation_id IN (SELECT conversation_id FROM recent)
			         AND (instr(lower(user_body), ?2) > 0 OR instr(lower(agent_body), ?2) > 0)
			   )
		`, cutoff.Unix(), lowerQuery, trimmedID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var matches []cc.IndexEntry
	for rows.Next() {
		var id, title, workspace string
		var modified int64
		if err := rows.Scan(&id, &title, &workspace, &modified); err != nil {
			return nil, err
		}
		if len(id) != 36 || uuid.Validate(id) != nil {
			continue
		}
		path := filepath.Join(brain, id)
		if pathsOnly && rawSessionPath(path) == path {
			continue
		}
		matches = append(matches, cc.IndexEntry{
			SessionID:   "ag-" + id,
			FullPath:    path,
			ProjectPath: antigravityWorkspaceDir(root, workspace),
			Summary:     title,
			Modified:    time.Unix(modified, 0).UTC().Format(time.RFC3339),
		})
	}
	return matches, rows.Err()
}

// antigravityFTSPrefilter builds an FTS5 MATCH expression that is a sound
// superset of case-insensitive substring matching on user_body/agent_body.
// Any token preceded by an ASCII separator must start at a token boundary in
// unicode61/ascii tokenizers (without custom tokenchars), so exact interior
// tokens and trailing prefix tokens cannot produce false negatives.
func antigravityFTSPrefilter(ddl, query string) (string, bool) {
	lowerDDL := strings.ToLower(ddl)
	if !strings.Contains(lowerDDL, "fts5") || strings.Contains(lowerDDL, "tokenchars") {
		return "", false
	}
	if strings.Contains(lowerDDL, "tokenize") &&
		!strings.Contains(lowerDDL, "unicode61") &&
		!strings.Contains(lowerDDL, "ascii") {
		return "", false
	}

	type ftsTerm struct {
		text   string
		prefix bool
	}
	var terms []ftsTerm
	i := 0
	for i < len(query) {
		if !isASCIIAlnum(query[i]) {
			i++
			continue
		}
		start := i
		for i < len(query) && isASCIIAlnum(query[i]) {
			i++
		}
		end := i
		// A token at index 0 or immediately after a non-ASCII byte may be the
		// suffix of a longer token in the indexed text.
		if start == 0 || !isASCIISep(query[start-1]) {
			continue
		}
		tok := strings.ToLower(query[start:end])
		// A token followed by an ASCII separator is bounded on both sides, so
		// it must exist as an exact whole token; otherwise it is a token prefix.
		exact := end < len(query) && isASCIISep(query[end])
		terms = append(terms, ftsTerm{text: tok, prefix: !exact})
	}
	if len(terms) == 0 {
		return "", false
	}

	var parts []string
	for _, t := range terms {
		if t.prefix && len(t.text) < 2 && len(terms) > 1 {
			continue
		}
		if t.prefix {
			parts = append(parts, `"`+t.text+`"*`)
		} else {
			parts = append(parts, `"`+t.text+`"`)
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	return "{user_body agent_body} : " + strings.Join(parts, " "), true
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isASCIISep(b byte) bool {
	return b < 0x80 && !isASCIIAlnum(b)
}

func antigravityWorkspaceDir(root, raw string) string {
	var uris []string
	if json.Unmarshal([]byte(raw), &uris) != nil {
		return ""
	}
	for _, raw := range uris {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") || !filepath.IsAbs(u.Path) {
			continue
		}
		dir := filepath.Clean(u.Path)
		brain := filepath.Join(root, "brain")
		if dir != brain && !strings.HasPrefix(dir, brain+string(filepath.Separator)) && !isAgentStoragePath(dir) && dirExists(dir) {
			return dir
		}
	}
	return ""
}

// runningAntigravityWorkspace finds the cwd of a single running resume of id.
// If more than one process is resuming the conversation, the cwd is ambiguous.
func runningAntigravityWorkspace(procs []runningProc, id string, workingDir func(int) string) string {
	if id == "" {
		return ""
	}
	var pid int
	for _, p := range procs {
		if !commandInvokes(p.cmdline, "agy") {
			continue
		}
		args := strings.Fields(p.cmdline)
		for i := 1; i+1 < len(args); i++ {
			if args[i] == "--conversation" && args[i+1] == id {
				if pid != 0 {
					return ""
				}
				pid = p.pid
				break
			}
		}
	}
	if pid == 0 {
		return ""
	}
	dir := workingDir(pid)
	if !filepath.IsAbs(dir) || isAgentStoragePath(dir) || !dirExists(dir) {
		return ""
	}
	return dir
}

func processWorkingDir(pid int) string {
	out, err := exec.Command("lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn0").Output()
	if err != nil {
		return ""
	}
	for _, field := range strings.Split(string(out), "\x00") {
		if name, ok := strings.CutPrefix(field, "n"); ok {
			return name
		}
	}
	return ""
}

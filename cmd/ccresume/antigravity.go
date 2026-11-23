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
	"time"

	"github.com/google/uuid"
	"github.com/tmc/cc"

	_ "modernc.org/sqlite"
)

// antigravityWorkspace reads the workspace recorded by Antigravity alongside
// brain/. The transcript may contain tool paths without recording a cwd.
func antigravityWorkspace(sessionPath, id string) string {
	root, _, ok := strings.Cut(sessionPath, string(filepath.Separator)+"brain"+string(filepath.Separator))
	if !ok || id == "" {
		return ""
	}
	db, err := openAntigravityIndex(root)
	if err != nil {
		return ""
	}
	defer db.Close()
	var raw string
	err = db.QueryRow("SELECT workspace_uris FROM conversation_summaries WHERE conversation_id = ?", id).Scan(&raw)
	if err != nil {
		return ""
	}
	return antigravityWorkspaceDir(root, raw)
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
	if _, err := os.Stat(filepath.Join(root, "conversation_summaries.db")); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	db, err := openAntigravityIndex(root)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var hasIndex bool
	err = db.QueryRow(`SELECT EXISTS (
		SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'conversations_fts'
	)`).Scan(&hasIndex)
	if err != nil || !hasIndex {
		return nil, err
	}
	// FTS token matching cannot find a selection that starts or ends in
	// the middle of a word, as text copied from a wrapped pane often does.
	rows, err := db.Query(`
		SELECT s.conversation_id, s.title, s.workspace_uris, unixepoch(s.last_modified_time)
		FROM conversation_summaries AS s
		WHERE unixepoch(s.last_modified_time) >= ?1
		  AND (instr(lower(s.conversation_id), ?2) > 0 OR lower(s.conversation_id) = ?3
		       OR instr(lower(s.title), ?2) > 0
		       OR s.conversation_id IN (
		           SELECT conversation_id FROM conversations_fts
		           WHERE instr(lower(user_body), ?2) > 0 OR instr(lower(agent_body), ?2) > 0
		       ))
	`, cutoff.Unix(), strings.ToLower(query), strings.TrimPrefix(strings.ToLower(query), "ag-"))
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

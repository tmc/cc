package main

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
)

// antigravityWorkspace reads the workspace recorded by Antigravity alongside
// brain/. The transcript may contain tool paths without recording a cwd.
func antigravityWorkspace(sessionPath, id string) string {
	root, _, ok := strings.Cut(sessionPath, string(filepath.Separator)+"brain"+string(filepath.Separator))
	if !ok || id == "" {
		return ""
	}
	u := url.URL{
		Scheme:   "file",
		Path:     filepath.Join(root, "conversation_summaries.db"),
		RawQuery: "mode=ro",
	}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return ""
	}
	defer db.Close()
	var raw string
	err = db.QueryRow("SELECT workspace_uris FROM conversation_summaries WHERE conversation_id = ?", id).Scan(&raw)
	if err != nil {
		return ""
	}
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

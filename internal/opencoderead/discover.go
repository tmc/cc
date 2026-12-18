package opencoderead

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Discover lists session headers for an OpenCode data home, a legacy
// storage tree, a database, or an individual session. Migrated sessions
// found in both locations are read from SQLite only.
func Discover(ctx context.Context, root string, since time.Time) ([]Session, error) {
	file, id, db := DatabasePath(root)
	info, err := os.Stat(file)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() && !db {
		if info.ModTime().Before(since) || !IsSessionPath(root) && !strings.HasPrefix(filepath.Base(root), "ses_") {
			return nil, nil
		}
		s, err := ReadSession(ctx, root)
		if err != nil && s.ID == "" && strings.HasPrefix(filepath.Base(root), "ses_") && ctx.Err() == nil {
			return nil, nil
		}
		if err != nil && (s.ID == "" || ctx.Err() != nil) {
			return nil, err
		}
		s.SourcePath = root
		s.Messages = nil
		return []Session{s}, nil
	}

	legacy := root
	if !db {
		file = filepath.Join(root, "opencode.db")
		if filepath.Base(root) != "session" {
			legacy = filepath.Join(root, "session")
			if _, err := os.Stat(legacy); os.IsNotExist(err) {
				legacy = filepath.Join(root, "storage", "session")
			}
		}
	}
	var sessions []Session
	seen := make(map[string]bool)
	if _, err := os.Stat(file); err == nil {
		headers, err := DatabaseSessions(ctx, file)
		if err != nil {
			return nil, err
		}
		for _, s := range headers {
			seen[s.ID] = true
			if id != "" && s.ID != id || unixMillis(s.Time.Updated).Before(since) {
				continue
			}
			s.SourcePath = file + "#" + s.ID
			sessions = append(sessions, s)
		}
	}
	if db {
		return sessions, nil
	}
	err = filepath.Walk(legacy, func(path string, info os.FileInfo, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || info.IsDir() || !strings.HasPrefix(info.Name(), "ses_") || !strings.HasSuffix(info.Name(), ".json") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		var s Session
		if json.Unmarshal(data, &s) != nil || !validID(s.ID) || seen[s.ID] {
			return nil
		}
		if info.ModTime().Before(since) && !activeSince(path, s.ID, since) {
			return nil
		}
		s.SourcePath = path
		sessions = append(sessions, s)
		return nil
	})
	return sessions, err
}

// A session record can be older than its last message or tool result.
func activeSince(path, id string, since time.Time) bool {
	root := openCodeStorageRoot(path)
	dir := filepath.Join(root, "message", id)
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		if info, err := f.Info(); err == nil && !info.ModTime().Before(since) {
			return true
		}
		data, err := os.ReadFile(filepath.Join(dir, f.Name()))
		var m struct{ ID string }
		if err != nil || json.Unmarshal(data, &m) != nil || !validID(m.ID) {
			continue
		}
		parts, _ := os.ReadDir(filepath.Join(root, "part", m.ID))
		for _, part := range parts {
			if part.IsDir() || !strings.HasSuffix(part.Name(), ".json") {
				continue
			}
			if info, err := part.Info(); err == nil && !info.ModTime().Before(since) {
				return true
			}
		}
	}
	return false
}

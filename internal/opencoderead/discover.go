package opencoderead

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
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
	type candidate struct {
		path string
		mod  time.Time
	}
	var cands []candidate
	err = filepath.Walk(legacy, func(path string, info os.FileInfo, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || info.IsDir() || !strings.HasPrefix(info.Name(), "ses_") || !strings.HasSuffix(info.Name(), ".json") {
			return nil
		}
		cands = append(cands, candidate{path: path, mod: info.ModTime()})
		return nil
	})
	if err != nil {
		return sessions, err
	}

	found := make([]*Session, len(cands))
	var wg sync.WaitGroup
	sem := make(chan struct{}, runtime.GOMAXPROCS(0))
	for i, c := range cands {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			data, err := os.ReadFile(c.path)
			if err != nil {
				return
			}
			var s Session
			if json.Unmarshal(data, &s) != nil || !validID(s.ID) || seen[s.ID] {
				return
			}
			if c.mod.Before(since) && unixMillis(s.Time.Updated).Before(since) && !activeSince(c.path, s.ID, since) {
				return
			}
			s.SourcePath = c.path
			found[i] = &s
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return sessions, err
	}
	for _, s := range found {
		if s != nil {
			sessions = append(sessions, *s)
		}
	}
	return sessions, nil
}

// A session record can be older than its last message or tool result.
func activeSince(path, id string, since time.Time) bool {
	root := openCodeStorageRoot(path)
	dir := filepath.Join(root, "message", id)
	dirInfo, err := os.Stat(dir)
	if err != nil {
		return false
	}
	// Adding a message updates message/<id>'s mtime. A session that has had no
	// new messages in over 24h before since cannot have active parts after since,
	// so avoid reading thousands of historical message and part directories.
	partGrace := since.Add(-24 * time.Hour)
	if dirInfo.ModTime().Before(partGrace) {
		return false
	}
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		if info, err := f.Info(); err == nil && !info.ModTime().Before(since) {
			return true
		}
		// OpenCode names message files <msgID>.json; check part/<stem> directly
		// before reading and decoding the message JSON.
		stem := strings.TrimSuffix(f.Name(), ".json")
		partDir := filepath.Join(root, "part", stem)
		partInfo, err := os.Stat(partDir)
		if !validID(stem) || os.IsNotExist(err) {
			data, rerr := os.ReadFile(filepath.Join(dir, f.Name()))
			var m struct{ ID string }
			if rerr != nil || json.Unmarshal(data, &m) != nil || !validID(m.ID) || m.ID == stem {
				continue
			}
			partDir = filepath.Join(root, "part", m.ID)
			partInfo, err = os.Stat(partDir)
		}
		if err != nil || partInfo.ModTime().Before(partGrace) {
			continue
		}
		parts, _ := os.ReadDir(partDir)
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

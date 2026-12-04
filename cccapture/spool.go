package cccapture

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// Event identifies a transcript that a hook observed. Transcript and CWD are
// absolute paths supplied by the harness. Append does not open either path.
type Event struct {
	Agent      string    `json:"agent"`
	Event      string    `json:"event"`
	SessionID  string    `json:"session_id"`
	Transcript string    `json:"transcript_path"`
	CWD        string    `json:"cwd"`
	Timestamp  time.Time `json:"timestamp"`
}

// A Spool stores one complete JSON line per *.jsonl file in Dir. Dir must
// be private to the user. Concurrent hook processes may share a spool.
type Spool struct {
	Dir string
}

var (
	eventName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
	sessionID = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,256}$`)
)

func eventPath(path string) bool {
	return len(path) <= 4096 && filepath.IsAbs(path) && utf8.ValidString(path) &&
		strings.IndexFunc(path, unicode.IsControl) < 0
}

// Append adds ev to the spool, creating Dir if necessary. It sets a zero
// Timestamp to the current time. A process interrupted during Append may
// leave a hidden temporary file, which readers should ignore.
func (s Spool) Append(ev Event) error {
	switch {
	case ev.Agent != "claude-code" && ev.Agent != "codex":
		return errors.New("invalid capture agent")
	case !eventName.MatchString(ev.Event):
		return errors.New("invalid hook event")
	case !sessionID.MatchString(ev.SessionID):
		return errors.New("invalid session id")
	case !eventPath(ev.Transcript):
		return errors.New("invalid transcript path")
	case !eventPath(ev.CWD):
		return errors.New("invalid working directory")
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now()
	}
	ev.Timestamp = ev.Timestamp.UTC()
	line, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("encode capture event: %w", err)
	}

	if err := os.MkdirAll(s.Dir, 0700); err != nil {
		return fmt.Errorf("create spool: %w", err)
	}
	info, err := os.Lstat(s.Dir)
	if err != nil {
		return fmt.Errorf("stat spool: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("spool requires a private directory")
	}
	id := rand.Text()
	tmp := filepath.Join(s.Dir, ".pending-"+id)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("create spool record: %w", err)
	}
	defer os.Remove(tmp)
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return fmt.Errorf("write spool record: %w", err)
	}
	// Request POSIX fsync for the file before publication and for the
	// directory afterwards. File.Sync on Darwin adds a drive-wide flush.
	if err := syscall.Fsync(int(f.Fd())); err != nil {
		f.Close()
		return fmt.Errorf("sync spool record: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close spool record: %w", err)
	}

	// Link publishes the complete record and, unlike Rename, cannot replace
	// a previously published record even if the names collide.
	if err := os.Link(tmp, filepath.Join(s.Dir, id+".jsonl")); err != nil {
		return fmt.Errorf("publish spool record: %w", err)
	}
	dir, err := os.Open(s.Dir)
	if err != nil {
		return fmt.Errorf("open spool: %w", err)
	}
	defer dir.Close()
	if err := syscall.Fsync(int(dir.Fd())); err != nil {
		return fmt.Errorf("sync spool: %w", err)
	}
	return nil
}

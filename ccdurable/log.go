package ccdurable

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// An Entry is one immutable transcript record.
type Entry struct {
	// Seq is the entry's position in the transcript, starting at 1.
	Seq  int64     `json:"seq"`
	Time time.Time `json:"time"`
	// Kind names the record. The kinds this package writes are
	// KindInput, KindWrite, KindReset, and KindFailure; ClaudeEntry
	// produces "claude." kinds from a harness's stream-json output.
	Kind string `json:"kind"`
	// Request is the ID of the submission that placed the entry, if any.
	Request string `json:"request,omitempty"`
	// Text is the entry's human-readable text.
	Text string `json:"text,omitempty"`
	// Data is the entry's raw payload, such as a stream-json line.
	Data json.RawMessage `json:"data,omitempty"`
}

// A Commit is one atomic write to a Log: entries to append and documents
// to replace. A Log stores each commit as one line, so either all of a
// commit survives a crash or none of it does.
type Commit struct {
	Seq     int64                      `json:"commit"`
	Time    time.Time                  `json:"time"`
	Entries []Entry                    `json:"entries,omitempty"`
	Docs    map[string]json.RawMessage `json:"docs,omitempty"`
}

// ErrClosed is returned by operations on a closed Log.
var ErrClosed = errors.New("ccdurable: log closed")

// A Log is an append-only commit log backed by a JSONL file.
//
// Every commit is one line, written with a single write call and, with
// Sync set, flushed before Commit returns. Open discards a torn final line,
// so a process killed mid-write loses at most the commit it was writing.
// A Log keeps the whole transcript in memory.
//
// A Log is safe for concurrent use. One process should own a log file at
// a time; there is no cross-process locking.
type Log struct {
	// Sync, if set, flushes the file after every commit.
	Sync bool

	mu      sync.Mutex
	f       *os.File
	commit  int64
	entries []Entry
	docs    map[string]doc
	changed chan struct{} // closed and replaced on every commit
	closed  bool
}

type doc struct {
	value  json.RawMessage
	commit int64 // commit that last set value
}

// Open opens or creates the log file at path and replays its commits.
func Open(path string) (*Log, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	l := &Log{f: f, docs: make(map[string]doc), changed: make(chan struct{})}
	if err := l.replay(); err != nil {
		f.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return l, nil
}

// replay reads every committed line and truncates a torn tail.
func (l *Log) replay() error {
	data, err := io.ReadAll(l.f)
	if err != nil {
		return err
	}
	good := 0
	for len(data[good:]) > 0 {
		rest := data[good:]
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			break // torn final line: no newline, never acknowledged
		}
		var c Commit
		if err := json.Unmarshal(rest[:i], &c); err != nil {
			if i+1 == len(rest) {
				break // undecodable final line: treat as torn
			}
			return fmt.Errorf("commit after byte %d: %w", good, err)
		}
		if c.Seq != l.commit+1 {
			return fmt.Errorf("commit %d follows commit %d", c.Seq, l.commit)
		}
		l.apply(c)
		good += i + 1
	}
	if good < len(data) {
		if err := l.f.Truncate(int64(good)); err != nil {
			return err
		}
	}
	_, err = l.f.Seek(int64(good), io.SeekStart)
	return err
}

func (l *Log) apply(c Commit) {
	l.commit = c.Seq
	l.entries = append(l.entries, c.Entries...)
	for name, v := range c.Docs {
		l.docs[name] = doc{value: v, commit: c.Seq}
	}
}

// Commit appends entries and replaces docs in one atomic commit and
// returns the stored entries with their sequence numbers and times set.
// The values in docs are marshaled with encoding/json.
func (l *Log) Commit(entries []Entry, docs map[string]any) ([]Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.commitLocked(entries, docs)
}

func (l *Log) commitLocked(entries []Entry, docs map[string]any) ([]Entry, error) {
	if l.closed {
		return nil, ErrClosed
	}
	now := time.Now().UTC()
	c := Commit{Seq: l.commit + 1, Time: now}
	next := l.head() + 1
	for _, e := range entries {
		e.Seq = next
		next++
		if e.Time.IsZero() {
			e.Time = now
		}
		c.Entries = append(c.Entries, e)
	}
	if len(docs) > 0 {
		c.Docs = make(map[string]json.RawMessage, len(docs))
		for name, v := range docs {
			b, err := json.Marshal(v)
			if err != nil {
				return nil, fmt.Errorf("marshal doc %s: %w", name, err)
			}
			c.Docs[name] = b
		}
	}
	line, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	if _, err := l.f.Write(append(line, '\n')); err != nil {
		// The file may now hold part of the line; refuse further commits
		// rather than append after it.
		l.closed = true
		return nil, fmt.Errorf("write commit %d: %w", c.Seq, err)
	}
	if l.Sync {
		if err := l.f.Sync(); err != nil {
			l.closed = true
			return nil, fmt.Errorf("sync commit %d: %w", c.Seq, err)
		}
	}
	l.apply(c)
	close(l.changed)
	l.changed = make(chan struct{})
	return c.Entries, nil
}

func (l *Log) head() int64 {
	if len(l.entries) == 0 {
		return 0
	}
	return l.entries[len(l.entries)-1].Seq
}

// Head returns the sequence number of the newest entry, or 0.
func (l *Log) Head() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.head()
}

// Entries returns up to limit entries with sequence numbers greater than
// after, oldest first. A limit of 0 or less means no limit.
func (l *Log) Entries(after int64, limit int) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.entriesLocked(after, limit)
}

func (l *Log) entriesLocked(after int64, limit int) []Entry {
	// Sequence numbers are dense from 1, so entry n is at index n-1.
	if after < 0 {
		after = 0
	}
	if after >= int64(len(l.entries)) {
		return nil
	}
	es := l.entries[after:]
	if limit > 0 && len(es) > limit {
		es = es[:limit]
	}
	return append([]Entry(nil), es...)
}

// Doc decodes the newest value of the named document into v.
// It reports whether the document exists.
func (l *Log) Doc(name string, v any) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.docLocked(name, v)
}

func (l *Log) docLocked(name string, v any) (bool, error) {
	d, ok := l.docs[name]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(d.value, v)
}

// Close closes the log file.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	l.closed = true
	close(l.changed)
	l.changed = make(chan struct{})
	f := l.f
	l.f = nil
	return f.Close()
}

// A View is what a watcher receives: a window of entries, the gap before
// it, and the documents that changed.
type View struct {
	// Entries are new entries, oldest first.
	Entries []Entry `json:"entries,omitempty"`
	// Gap, if set, says entries between the watcher's cursor and
	// Entries[0] were skipped to keep the view within its window.
	Gap *Gap `json:"gap,omitempty"`
	// Docs holds the newest value of each document that changed.
	Docs map[string]json.RawMessage `json:"docs,omitempty"`
	// Head is the newest entry's sequence number.
	Head int64 `json:"head"`
}

// A Gap is a run of entries a view skipped: those with sequence numbers
// greater than After and less than Before.
type Gap struct {
	After  int64 `json:"after"`
	Before int64 `json:"before"`
}

// A Watch follows a Log. Use Log.Watch; the zero value is not usable.
//
// A Watch reads from the log rather than queueing commits, so a slow
// watcher costs no memory: its next view folds every commit it missed,
// and skips older entries past its window, reporting them as a Gap.
type Watch struct {
	l      *Log
	window int
	cursor int64 // newest entry delivered
	commit int64 // newest commit whose docs were delivered
	first  bool
}

// Watch returns a watch whose first view holds the entries after from,
// at most window of them, and every document. A from of 0 starts at the
// newest window entries. A window of 0 or less defaults to 50.
func (l *Log) Watch(from int64, window int) *Watch {
	if window <= 0 {
		window = 50
	}
	return &Watch{l: l, window: window, cursor: from, commit: 0, first: true}
}

// Next returns the next view. The first call returns at once; later calls
// block until a commit lands or ctx is done.
func (w *Watch) Next(ctx context.Context) (View, error) {
	for {
		w.l.mu.Lock()
		if w.l.closed {
			w.l.mu.Unlock()
			return View{}, ErrClosed
		}
		if w.first || w.l.head() > w.cursor || w.l.commit > w.commit {
			v := w.viewLocked()
			w.l.mu.Unlock()
			return v, nil
		}
		changed := w.l.changed
		w.l.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return View{}, ctx.Err()
		}
	}
}

func (w *Watch) viewLocked() View {
	l := w.l
	v := View{Head: l.head()}
	from := w.cursor
	if w.first && from <= 0 {
		from = max(0, v.Head-int64(w.window))
		if from > 0 {
			v.Gap = &Gap{After: 0, Before: from + 1}
		}
	} else if v.Head-from > int64(w.window) {
		skip := v.Head - int64(w.window)
		v.Gap = &Gap{After: from, Before: skip + 1}
		from = skip
	}
	v.Entries = l.entriesLocked(from, 0)
	for name, d := range l.docs {
		if d.commit > w.commit {
			if v.Docs == nil {
				v.Docs = make(map[string]json.RawMessage)
			}
			v.Docs[name] = d.value
		}
	}
	w.first = false
	w.cursor = v.Head
	w.commit = l.commit
	return v
}

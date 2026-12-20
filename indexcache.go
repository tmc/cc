package cc

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/tmc/cc/ccfs"
	"github.com/tmc/cc/ccgit"
	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/internal/antigravityread"
	"github.com/tmc/cc/internal/indexredact"
	"github.com/tmc/cc/internal/nacread"
	"github.com/tmc/cc/internal/opencoderead"
)

// Building an index entry for a harness without its own index file means
// parsing the session transcript: an antigravity brain holding a week of
// conversations is on the order of a gigabyte, which no interactive command
// can afford to re-read on every run. entryCache memoizes those entries on
// disk, keyed by session path and validated against a stamp of the files the
// entry was derived from, so a session is parsed once and then only again when
// its transcript changes.
type entryCache struct {
	mu      sync.Mutex
	flushMu sync.Mutex // serializes disk flushes without blocking in-memory get/put
	cacheFormat
	path       string
	revision   os.FileInfo // inode of the cache snapshot; each write renames a new file
	redactor   *ccredact.Redactor
	dirty      bool
	dirtyGen   uint64
	flushedGen uint64
}

type cachedEntry struct {
	Stamp string     `json:"stamp"`
	Entry IndexEntry `json:"entry"`
}

type cachedSummary struct {
	Stamp      string         `json:"stamp"`
	Version    int            `json:"version,omitempty"`
	Offset     int64          `json:"offset,omitempty"`
	PrefixHash string         `json:"prefixHash,omitempty"`
	Summary    SessionSummary `json:"summary"`
}

// cacheFormat is the on-disk layout. Renaming the file discards every record,
// including antigravity ones that take a gigabyte parse to rebuild; to
// invalidate records after a change to what is derived from a session, raise
// sessionVersion or antigravityVersion instead.
type cacheFormat struct {
	Mode      string                   `json:"mode,omitempty"`
	Entries   map[string]cachedEntry   `json:"entries"`
	Summaries map[string]cachedSummary `json:"summaries,omitempty"`
}

var sessionCache entryCache

// The versions of the code that derives cached records from sessions. A
// record's stamp carries the version of the code that built it, so raising a
// version makes the records it covers miss and be rebuilt, while records of
// other harnesses are kept. Raise sessionVersion when a reader or [Summarize]
// changes what it derives from a session of any harness but antigravity, and
// antigravityVersion when it changes for antigravity. Version 0 adds nothing to
// the stamp, matching records written before versions existed.
const (
	// Updated readers count live messages and prefer full Antigravity logs.
	sessionVersion     = 2
	antigravityVersion = 1
)

func cacheFile() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "cc", "sessionentries-v1.json"), nil
}

// stampFiles renders the size and modification time of paths as a validity
// stamp. Missing files contribute nothing, so a stamp stays stable as long as
// the files the entry was built from do.
func stampFiles(paths ...string) string {
	s := ""
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		s += fmt.Sprintf("%s:%d:%d;", filepath.Base(p), info.Size(), info.ModTime().UnixNano())
	}
	return s
}

// cacheStamp avoids storing a source filename in a validity stamp.
func cacheStamp(stamp string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(stamp)))
}

// get returns the entry cached for key, if it was built from the same files.
func (c *entryCache) get(key, stamp string) (IndexEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if stamp == "" || !c.load() {
		return IndexEntry{}, false
	}
	record, ok := c.Entries[indexredact.SourceKey(key)]
	if !ok || record.Stamp != cacheStamp(stamp) {
		return IndexEntry{}, false
	}
	e := record.Entry
	e.FullPath = key
	if c.redactor != nil {
		e.ProjectPath = expandCacheHome(e.ProjectPath, c.redactor.Home)
	}
	return e, true
}

// put records entry under key. Nothing is written until flush.
func (c *entryCache) put(key, stamp string, entry IndexEntry) IndexEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if stamp == "" || !c.load() {
		return entry
	}
	e := protectEntry(c.redactor, entry)
	record := cachedEntry{Stamp: cacheStamp(stamp), Entry: e}
	// Read the source again if the stored ID or workspace would send a
	// resume command to the wrong session or directory.
	if c.redactor != nil && (entry.SessionID != e.SessionID || entry.ProjectPath != expandCacheHome(e.ProjectPath, c.redactor.Home)) {
		record.Stamp = ""
	}
	c.Entries[indexredact.SourceKey(key)] = record
	c.dirty = true
	c.dirtyGen++
	e.SessionID, e.FullPath, e.ProjectPath = entry.SessionID, entry.FullPath, entry.ProjectPath
	return e
}

func cacheTranscript() *ccredact.Transcript {
	// load disables the cache if the configuration is invalid.
	r, _ := indexredact.New()
	if r == nil {
		return nil
	}
	return &ccredact.Transcript{Redactor: *r}
}

func expandCacheHome(path, home string) string {
	if path == "~" || strings.HasPrefix(path, "~"+string(os.PathSeparator)) {
		return home + path[1:]
	}
	return path
}

func protectEntry(r *ccredact.Redactor, e IndexEntry) IndexEntry {
	if r != nil {
		e.SessionID, _ = r.String(e.SessionID)
		e.FullPath, _ = r.String(e.FullPath)
		e.ProjectPath, _ = r.String(e.ProjectPath)
		e.GitBranch, _ = r.String(e.GitBranch)
		e.FirstPrompt, _ = r.String(e.FirstPrompt)
		e.Summary, _ = r.String(e.Summary)
		e.Created, _ = r.String(e.Created)
		e.Modified, _ = r.String(e.Modified)
	}
	return e
}

func protectSummary(r *ccredact.Redactor, s SessionSummary) SessionSummary {
	// Cached git metadata from older releases is resolved again by callers.
	s.GitContext = ccgit.GitContext{}
	if r != nil {
		s.SessionID, _ = r.String(s.SessionID)
		s.File, _ = r.String(s.File)
		s.Project, _ = r.String(s.Project)
		s.CWD, _ = r.String(s.CWD)
		s.DistinctCWDs = slices.Clone(s.DistinctCWDs)
		for i, cwd := range s.DistinctCWDs {
			s.DistinctCWDs[i], _ = r.String(cwd)
		}
		s.GitBranch, _ = r.String(s.GitBranch)
		s.Version, _ = r.String(s.Version)
		s.Slug, _ = r.String(s.Slug)
		s.Model, _ = r.String(s.Model)
		s.FirstPrompt, _ = r.String(s.FirstPrompt)
		s.CustomTitle, _ = r.String(s.CustomTitle)
	}
	return s
}

func cacheMode(r *ccredact.Redactor) string {
	if r != nil {
		return "redacted-v1"
	}
	return "plain-v1"
}

// load reads a cache snapshot. c.mu must be held. A configuration error
// disables the cache so it cannot turn into an unredacted write.
func (c *entryCache) load() bool {
	path, err := cacheFile()
	if err != nil {
		return false
	}
	r, err := indexredact.New()
	if err != nil {
		return false
	}
	mode := cacheMode(r)
	if path == c.path && mode == c.Mode && (r == nil || r.Home == c.redactor.Home) {
		return true
	}
	c.path, c.redactor, c.dirty = path, r, false
	if err := c.read(mode); err != nil {
		c.path, c.dirty = "", false
		return false
	}
	if c.dirty { // publish the initial revision or replace an obsolete format
		if err := c.save(); err != nil {
			c.path, c.dirty = "", false
			return false
		}
	}
	return c.path != ""
}

func (c *entryCache) read(mode string) error {
	c.cacheFormat = cacheFormat{Mode: mode, Entries: map[string]cachedEntry{}, Summaries: map[string]cachedSummary{}}
	c.revision = nil
	file, err := os.Open(c.path)
	if os.IsNotExist(err) {
		// Publish the initial revision before a writer can stage an entry.
		c.dirty = true
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	if c.revision, err = file.Stat(); err != nil {
		return err
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return err
	}
	var f cacheFormat
	if err := json.Unmarshal(data, &f); err != nil {
		// A damaged cache is disposable.
		c.dirty = true
		return nil
	}
	if f.Mode == mode {
		if f.Entries != nil {
			c.Entries = f.Entries
		}
		if f.Summaries != nil {
			c.Summaries = f.Summaries
		}
		return nil
	}
	c.dirty = true
	if c.redactor != nil || f.Mode != "" {
		// Plain records have already lost the context needed to withhold tool
		// results and redact credentials before truncation. Rebuild them from
		// source. In the other direction only the source has the original text.
		return nil
	}
	// The user opted out. Preserve results from older, path-keyed caches.
	for key, e := range f.Entries {
		e.Stamp = cacheStamp(e.Stamp)
		c.Entries[indexredact.SourceKey(key)] = e
	}
	for key, s := range f.Summaries {
		s.Stamp = cacheStamp(s.Stamp)
		c.Summaries[indexredact.SourceKey(key)] = s
	}
	return nil
}

// flush writes pending updates to disk. Concurrent callers coalesce: while one
// goroutine marshals and writes a snapshot under flushMu, other goroutines can
// continue reading and staging updates under mu and share the next flush.
func (c *entryCache) flush() {
	c.mu.Lock()
	if !c.dirty {
		c.mu.Unlock()
		return
	}
	targetGen := c.dirtyGen
	c.mu.Unlock()

	c.flushMu.Lock()
	defer c.flushMu.Unlock()

	c.mu.Lock()
	if !c.dirty || c.flushedGen >= targetGen {
		c.mu.Unlock()
		return
	}
	// A change of policy discards pending records from the previous mode.
	if !c.load() || !c.dirty {
		c.mu.Unlock()
		return
	}
	gen := c.dirtyGen
	path := c.path
	rev := c.revision
	snap := cacheFormat{
		Mode:      c.Mode,
		Entries:   maps.Clone(c.Entries),
		Summaries: maps.Clone(c.Summaries),
	}
	c.mu.Unlock()

	newRev, stale, err := writeSnapshot(path, rev, &snap)

	c.mu.Lock()
	defer c.mu.Unlock()
	if stale {
		if c.path == path && sameCacheFile(c.revision, rev) {
			c.path, c.dirty = "", false
		}
		return
	}
	if err == nil && c.path == path && sameCacheFile(c.revision, rev) {
		c.revision = newRev
		c.flushedGen = gen
		if c.dirtyGen == gen {
			c.dirty = false
		}
	}
}

func writeSnapshot(path string, rev os.FileInfo, snap *cacheFormat) (newRev os.FileInfo, stale bool, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, false, err
	}
	lock, err := lockCache(path)
	if err != nil {
		return nil, false, err
	}
	defer lock.Close()
	info, err := os.Stat(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, false, err
	}
	if !sameCacheFile(info, rev) {
		return nil, true, nil
	}
	pruneFormat(snap)
	data, err := json.Marshal(snap)
	if err != nil {
		return nil, false, err
	}
	if err := ccfs.WriteFileAtomic(path, data, 0o600); err != nil {
		return nil, false, err
	}
	newRev, err = os.Stat(path)
	return newRev, false, err
}

// save publishes the snapshot if no other process has replaced it since it
// was read. In particular, an old writer cannot put a forgotten session back.
func (c *entryCache) save() error {
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return err
	}
	lock, err := lockCache(c.path)
	if err != nil {
		return err
	}
	defer lock.Close()
	info, err := os.Stat(c.path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if !sameCacheFile(info, c.revision) {
		c.path, c.dirty = "", false // pick up the newer snapshot on the next lookup
		return nil
	}
	c.prune()
	return c.write()
}

func sameCacheFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.ModTime() == b.ModTime() && a.Size() == b.Size()
}

func lockCache(path string) (*os.File, error) {
	f, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := ccfs.LockFile(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// write replaces the cache under its sidecar flock.
func (c *entryCache) write() error {
	data, err := json.Marshal(c.cacheFormat)
	if err != nil {
		return err
	}
	if err := ccfs.WriteFileAtomic(c.path, data, 0o600); err != nil {
		return err
	}
	c.revision, err = os.Stat(c.path)
	c.dirty = err != nil
	return err
}

// ForgetCachedSessions removes the entries and summaries for the given source
// paths from the on-disk cache. A subsequent read can cache the source again.
func ForgetCachedSessions(paths ...string) error {
	if len(paths) == 0 {
		return nil
	}
	return updateSessionCache(paths)
}

// RedactSessionCache discards cached text written without redaction. The next
// lookup rebuilds it from the source. It is a no-op if redaction is disabled.
func RedactSessionCache() error {
	r, err := indexredact.New()
	if err != nil || r == nil {
		return err
	}
	return updateSessionCache(nil)
}

func updateSessionCache(paths []string) error {
	path, err := cacheFile()
	if err != nil {
		return err
	}
	c := &sessionCache
	c.flushMu.Lock()
	defer c.flushMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if path == c.path {
			c.path, c.dirty = "", false
		}
		return nil
	} else if err != nil {
		return err
	}
	lock, err := lockCache(path)
	if err != nil {
		return err
	}
	defer lock.Close()
	r, err := indexredact.New()
	if err != nil {
		return err
	}
	snapshot := &entryCache{path: path, redactor: r}
	if err := snapshot.read(cacheMode(r)); err != nil {
		return err
	}
	if c.dirty && c.path == path && c.Mode == snapshot.Mode && sameCacheFile(c.revision, snapshot.revision) {
		// Keep unrelated writes staged by this process in the same revision.
		snapshot.cacheFormat, snapshot.dirty = c.cacheFormat, true
	}
	home, _ := os.UserHomeDir()
	for _, source := range paths {
		key := source
		if !strings.HasPrefix(source, indexredact.SourceKeyPrefix) {
			key = indexredact.SourceKey(expandCacheHome(source, home))
		}
		if _, ok := snapshot.Entries[key]; ok {
			delete(snapshot.Entries, key)
			snapshot.dirty = true
		}
		if _, ok := snapshot.Summaries[key]; ok {
			delete(snapshot.Summaries, key)
			snapshot.dirty = true
		}
	}
	if snapshot.dirty || len(paths) != 0 {
		// Even a source absent on disk may be staged by a concurrent writer.
		// Advancing the revision prevents it publishing the old snapshot.
		if err := snapshot.write(); err != nil {
			return err
		}
	}
	if c.path == path {
		c.cacheFormat, c.redactor, c.revision, c.dirty = snapshot.cacheFormat, r, snapshot.revision, false
	}
	return nil
}

// prune drops records for sessions that no longer exist once the cache grows large.
func (c *entryCache) prune() {
	pruneFormat(&c.cacheFormat)
}

func pruneFormat(f *cacheFormat) {
	const maxRecords = 10000
	if len(f.Entries)+len(f.Summaries) <= maxRecords {
		return
	}
	home, _ := os.UserHomeDir()
	for k, e := range f.Entries {
		if _, err := os.Stat(sessionSource(expandCacheHome(e.Entry.FullPath, home))); err != nil {
			delete(f.Entries, k)
		}
	}
	for k, s := range f.Summaries {
		if _, err := os.Stat(sessionSource(expandCacheHome(s.Summary.File, home))); err != nil {
			delete(f.Summaries, k)
		}
	}
}

// sessionStamp renders the validity stamp for the session at path: the file
// itself, or, for a session held in a directory, the transcripts it is read
// from, followed by the version of the code that derives records from it.
func sessionStamp(path string) string {
	if store, _, ok := nacread.Split(path); ok {
		return stampFiles(store, store+"-wal")
	}
	var s string
	if db, _, ok := opencoderead.DatabasePath(path); ok {
		s = stampFiles(db, db+"-wal")
	} else {
		info, err := os.Stat(path)
		if err != nil {
			return ""
		}
		chunks := antigravityread.ChunkDir(path)
		if chunks == "" && info.IsDir() {
			logs := filepath.Join(path, ".system_generated", "logs")
			s = stampFiles(filepath.Join(logs, "transcript.jsonl"), filepath.Join(logs, "transcript_full.jsonl"))
			if s == "" {
				transcript, _ := antigravityread.TranscriptFile(path)
				chunks = antigravityread.ChunkDir(transcript)
			}
		} else if chunks == "" {
			s = stampFiles(path)
			if msgDir := opencoderead.MessageDir(path); msgDir != "" {
				s += stampFiles(msgDir)
			}
		}
		if chunks != "" {
			files, _ := os.ReadDir(chunks)
			for _, f := range files {
				if filepath.Ext(f.Name()) == ".jsonl" {
					s += stampFiles(filepath.Join(chunks, f.Name()))
				}
			}
		}
	}
	if s == "" {
		return ""
	}
	v := sessionVersion
	if Harness(path) == "antigravity" {
		v = antigravityVersion
	}
	if v > 0 {
		s += fmt.Sprintf("v%d;", v)
	}
	return s
}

// SummarizeFileCached is [SummarizeFile] backed by an on-disk cache of
// summaries, keyed by path and invalidated when the session's size or
// modification time changes. Summarizing a large transcript costs a full parse,
// which an interactive command re-runs on every invocation; a session that has
// not changed is summarized once. The cache redacts session text by default.
// A lookup rereads the source when redaction changes a workspace or session ID
// needed for resume. Set CC_INDEX_REDACT=false to store the original text.
func SummarizeFileCached(ctx context.Context, path string) (SessionSummary, error) {
	stamp := sessionStamp(path)
	if s, ok := sessionCache.getSummary(path, stamp); ok {
		s.GitContext = ccgit.GitContext{} // legacy records may include resolved metadata
		return s, nil
	}
	if s, ok, err := summarizeClaudeTailCached(ctx, path); err != nil {
		return s, err
	} else if ok {
		return s, nil
	}
	s, err := summarizeFile(ctx, path, cacheTranscript())
	if err != nil {
		return s, err
	}
	var offset int64
	var prefixHash string
	var version int
	if isAppendableClaudeJSONL(path) {
		offset, prefixHash, stamp = claudeTailMeta(path, stamp)
		if offset > 0 {
			version = sessionVersion
		}
	}
	s = sessionCache.putSummaryMeta(path, stamp, s, offset, prefixHash, version)
	sessionCache.flush()
	return s, nil
}

func isAppendableClaudeJSONL(path string) bool {
	return Harness(path) == "claude" && nativeSession(path) == "" && strings.HasSuffix(path, ".jsonl")
}

func filePrefixHash(f *os.File, size int64) string {
	if size <= 0 {
		return ""
	}
	n := min(size, int64(4096))
	buf := make([]byte, n)
	got, err := f.ReadAt(buf, 0)
	if err != nil && err != io.EOF || got == 0 {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(buf[:got]))
}

func fileEndsWithNewline(f *os.File, offset int64) bool {
	if offset <= 0 {
		return false
	}
	var b [1]byte
	n, err := f.ReadAt(b[:], offset-1)
	return (err == nil || err == io.EOF) && n == 1 && b[0] == '\n'
}

func claudeStamp(path string, info os.FileInfo) string {
	s := fmt.Sprintf("%s:%d:%d;", filepath.Base(path), info.Size(), info.ModTime().UnixNano())
	if sessionVersion > 0 {
		s += fmt.Sprintf("v%d;", sessionVersion)
	}
	return s
}

func claudeTailMeta(path, fallbackStamp string) (offset int64, prefixHash, stamp string) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", fallbackStamp
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return 0, "", fallbackStamp
	}
	stamp = claudeStamp(path, info)
	if !fileEndsWithNewline(f, info.Size()) {
		return 0, "", stamp
	}
	return info.Size(), filePrefixHash(f, info.Size()), stamp
}

// summarizeClaudeTailCached incrementally folds newly appended lines into a
// previously cached Claude JSONL summary when the file grew with an unchanged
// prefix and FirstPrompt is already finalized.
func summarizeClaudeTailCached(ctx context.Context, path string) (SessionSummary, bool, error) {
	if !isAppendableClaudeJSONL(path) {
		return SessionSummary{}, false, nil
	}
	prev, prevOffset, prevPrefix, ok := sessionCache.getResumeSummary(path)
	if !ok {
		return SessionSummary{}, false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return SessionSummary{}, false, nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= prevOffset {
		return SessionSummary{}, false, nil
	}
	if !fileEndsWithNewline(f, prevOffset) || filePrefixHash(f, info.Size()) != prevPrefix {
		return SessionSummary{}, false, nil
	}
	endOffset := info.Size()
	s, err := summarizeFileTail(ctx, f, prev, prevOffset, endOffset)
	if err != nil {
		return SessionSummary{}, false, err
	}
	nextOffset := int64(0)
	if fileEndsWithNewline(f, endOffset) {
		nextOffset = endOffset
	}
	s = sessionCache.putSummaryMeta(path, claudeStamp(path, info), s, nextOffset, prevPrefix, sessionVersion)
	sessionCache.flush()
	return s, true, nil
}

func (c *entryCache) getResumeSummary(key string) (SessionSummary, int64, string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.load() {
		return SessionSummary{}, 0, "", false
	}
	record, ok := c.Summaries[indexredact.SourceKey(key)]
	if !ok || record.Stamp == "" || record.Version != sessionVersion || record.Offset <= 0 || record.PrefixHash == "" {
		return SessionSummary{}, 0, "", false
	}
	if record.Summary.SessionID == "" || record.Summary.FirstPrompt == "" {
		return SessionSummary{}, 0, "", false
	}
	s := record.Summary
	s.File = key
	s.GitContext = ccgit.GitContext{}
	s.DistinctCWDs = slices.Clone(s.DistinctCWDs)
	s.ModelHistory = slices.Clone(s.ModelHistory)
	if c.redactor != nil {
		s.CWD = expandCacheHome(s.CWD, c.redactor.Home)
		for i, path := range s.DistinctCWDs {
			s.DistinctCWDs[i] = expandCacheHome(path, c.redactor.Home)
		}
	}
	return s, record.Offset, record.PrefixHash, true
}

func (c *entryCache) getSummary(key, stamp string) (SessionSummary, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if stamp == "" || !c.load() {
		return SessionSummary{}, false
	}
	record, ok := c.Summaries[indexredact.SourceKey(key)]
	if !ok || record.Stamp != cacheStamp(stamp) {
		return SessionSummary{}, false
	}
	s := record.Summary
	s.File = key
	s.DistinctCWDs = slices.Clone(s.DistinctCWDs)
	s.ModelHistory = slices.Clone(s.ModelHistory)
	if c.redactor != nil {
		s.CWD = expandCacheHome(s.CWD, c.redactor.Home)
		for i, path := range s.DistinctCWDs {
			s.DistinctCWDs[i] = expandCacheHome(path, c.redactor.Home)
		}
	}
	return s, true
}

func (c *entryCache) putSummary(key, stamp string, s SessionSummary) SessionSummary {
	return c.putSummaryMeta(key, stamp, s, 0, "", 0)
}

func (c *entryCache) putSummaryMeta(key, stamp string, s SessionSummary, offset int64, prefixHash string, version int) SessionSummary {
	c.mu.Lock()
	defer c.mu.Unlock()
	if stamp == "" || !c.load() {
		return s
	}
	safe := protectSummary(c.redactor, s)
	record := cachedSummary{
		Stamp:      cacheStamp(stamp),
		Version:    version,
		Offset:     offset,
		PrefixHash: prefixHash,
		Summary:    safe,
	}
	if r := c.redactor; r != nil {
		match := func(path, stored string) bool { return path == expandCacheHome(stored, r.Home) }
		if s.SessionID != safe.SessionID || !match(s.CWD, safe.CWD) || !slices.EqualFunc(s.DistinctCWDs, safe.DistinctCWDs, match) {
			record.Stamp = "" // the original paths are needed to resume
			record.Offset = 0
		}
	}
	c.Summaries[indexredact.SourceKey(key)] = record
	c.dirty = true
	c.dirtyGen++
	safe.SessionID, safe.File, safe.CWD, safe.DistinctCWDs = s.SessionID, s.File, s.CWD, s.DistinctCWDs
	return safe
}

package cc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tmc/cc/ccgit"
	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/internal/antigravityread"
	"github.com/tmc/cc/internal/codexread"
	"github.com/tmc/cc/internal/geminiread"
	"github.com/tmc/cc/internal/indexredact"
	"github.com/tmc/cc/internal/nacread"
	"github.com/tmc/cc/internal/opencoderead"
	"github.com/tmc/cc/internal/otelread"
	"github.com/tmc/cc/internal/piread"
)

// Reader reads entries from a JSONL session file.
// The zero value is not usable; use NewReader.
type Reader struct {
	journal []Entry // whole-document readers (Gemini journals, OpenCode exports)
	ctx     context.Context
	scanner *bufio.Scanner
	err     error
	entry   Entry
	n       int

	currentSessionID string
	buffered         Entry
	hasBuffered      bool
	usage            codexFold
	decoder          lineDecoder
}

// codexFold attaches the facts Codex reports on their own lines — the token
// counts of a finished request and the model of the current turn — to the
// assistant messages they belong to.
//
// Codex reports usage as one token_count event per request rather than a field
// on the message, and the events do not line up one-to-one with assistant
// entries: several can arrive between two of them, tool calls and reasoning sit
// in between, and a rate-limit refresh re-sends the last counter unchanged. So
// the fold sums successive events into the most recent assistant message and
// skips a repeat whose running total has not moved, which would otherwise count
// one request's tokens twice.
//
// The model arrives the other way round, on a turn_context line before the
// turn's messages, so it is stamped onto each assistant message as it is seen.
type codexFold struct {
	inherited bool
	assistant *Message
	total     *Usage
	mirror    *Usage // modern record awaiting its legacy token_count
	model     string
}

// see records entry as the message later token_count entries belong to, and
// stamps it with the turn's model when the harness records one per turn.
func (f *codexFold) see(entry Entry) {
	switch entry.Subtype {
	case "session_meta":
		*f = codexFold{inherited: entry.Inherited}
	case "compact_boundary":
		f.assistant = nil
		f.mirror = nil
		// A resumed rollout can start with a saved counter and then
		// repeat it before the first new request.
		f.total = entry.UsageTotal
	case "turn_context":
		f.assistant = nil
		f.mirror = nil
		f.model = entry.TurnModel
	}
	if entry.Message == nil || entry.Message.Role != "assistant" || entry.Type == "api-request-blob" {
		return
	}
	f.mirror = nil
	f.assistant = entry.Message
	if f.assistant.Model == "" {
		f.assistant.Model = f.model
	}
}

// apply folds native counters exactly once. A normalized stream already
// contains the result of folding, including any unattributed counters.
// revised reports an update to the previous assistant for Tail.Poll.
func (f *codexFold) apply(e *Entry, native bool) (keep, revised bool) {
	if f.inherited && !e.Inherited {
		*f = codexFold{}
	}
	f.inherited = e.Inherited
	if !native {
		f.see(*e)
		return true, false
	}
	switch e.Subtype {
	case "token_usage_record":
		if e.Usage == nil {
			return true, false
		}
		f.mirror = e.Usage
		if e.TurnModel == "" {
			e.TurnModel = f.model
		}
		m := f.assistant
		// A compaction or subagent can have its own record without an
		// assistant message. Never charge it to a previous metered call.
		if m == nil || m.Usage != nil || m.Model != "" && e.TurnModel != "" && m.Model != e.TurnModel {
			return true, false
		}
		if m.Model == "" {
			m.Model = e.TurnModel
		}
		m.Usage, m.RequestID = e.Usage, e.RequestID
		e.Usage = nil
		return true, true
	case "token_count":
		mirror := f.mirror
		f.mirror = nil
		if e.Usage == nil {
			return true, false
		}
		if sameUsage(mirror, e.Usage) {
			// Legacy totals reset on compaction, so compare the request,
			// not the thread total. Remember this total for rate refreshes.
			f.total = e.UsageTotal
		} else {
			duplicate := sameUsage(f.total, e.UsageTotal)
			if !f.add(*e) {
				return true, false
			}
			revised = !duplicate
		}
		e.Usage, e.UsageTotal = nil, nil
		return e.RateLimits != nil, revised
	default:
		f.see(*e)
		return true, false
	}
}

// add folds one token_count entry into the preceding assistant message and
// reports whether it was consumed. Because Message is a pointer, an entry
// already returned to the caller gains the usage too — the alternative is
// dropping it, since the counter always arrives after the message it describes.
//
// A repeated counter is consumed and discarded. An event with no assistant
// message before it is not consumed: it describes a request whose message is
// not in this file — Codex emits them for a sub-agent turn, and a tail read
// starts mid-session — and attributing it to a later message would bill the
// wrong request, so the caller emits it as its own entry instead and
// [github.com/tmc/cc/ccusage.FromEntries] counts it unattributed.
func (f *codexFold) add(entry Entry) bool {
	if sameUsage(f.total, entry.UsageTotal) {
		return true // running total unmoved: the same request, reported twice.
	}
	if entry.UsageTotal != nil {
		f.total = entry.UsageTotal
	}
	if f.assistant == nil {
		return false
	}
	f.assistant.Usage = addUsage(f.assistant.Usage, entry.Usage)
	return true
}

// sameUsage reports whether a and b are both present and carry the same four
// token counts.
func sameUsage(a, b *Usage) bool {
	if a == nil || b == nil {
		return false
	}
	return a.InputTokens == b.InputTokens && a.OutputTokens == b.OutputTokens &&
		a.CacheReadInputTokens == b.CacheReadInputTokens &&
		a.CacheCreationInputTokens == b.CacheCreationInputTokens
}

// addUsage returns the sum of dst and src without mutating either: the usage a
// token_count entry carries is handed to callers as part of that entry, so it
// must not become an accumulator.
func addUsage(dst, src *Usage) *Usage {
	if src == nil {
		return dst
	}
	sum := *src
	if dst != nil {
		sum = *dst
		sum.InputTokens += src.InputTokens
		sum.OutputTokens += src.OutputTokens
		sum.CacheReadInputTokens += src.CacheReadInputTokens
		sum.CacheCreationInputTokens += src.CacheCreationInputTokens
	}
	return &sum
}

// NewReader creates a Reader from an io.Reader. The context is checked
// cooperatively during Next so callers can cancel long reads.
func NewReader(ctx context.Context, r io.Reader) *Reader {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, initialBufferSize), MaxLineSize)
	return &Reader{ctx: ctx, scanner: s}
}

// Next advances to the next entry. Returns false at EOF, on error, or when
// the reader's context is canceled.
func (r *Reader) Next() bool {
	if r.err != nil {
		return false
	}
	if err := r.ctx.Err(); err != nil {
		r.err = err
		return false
	}
	if r.hasBuffered {
		r.entry, r.buffered, r.hasBuffered = r.buffered, Entry{}, false
	} else {
		var ok bool
		r.entry, ok = r.next()
		if !ok {
			return false
		}
	}
	// Look past counters before exposing an assistant, including when
	// two assistant entries are adjacent. The message is shared with
	// codexFold, so later counters can still complete it.
	if r.entry.Message != nil && r.entry.Message.Role == "assistant" {
		r.buffered, r.hasBuffered = r.next()
	}
	return true
}

func (r *Reader) next() (Entry, bool) {
	if len(r.journal) > 0 {
		return r.first()
	}
	for r.scanner.Scan() {
		line := r.scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		r.n++
		if r.n%256 == 0 {
			if err := r.ctx.Err(); err != nil {
				r.err = err
				return Entry{}, false
			}
		}
		if r.n == 1 {
			// A pretty-printed export may have just the opening brace
			// on the first line. Check the key before reading to EOF.
			first := bytes.TrimSpace(line)
			if bytes.Equal(first, []byte("{")) && r.scanner.Scan() {
				line = r.scanner.Bytes()
				first = append([]byte("{"), bytes.TrimSpace(line)...)
			}
			if kind := commandStream(first); kind != "" {
				r.journal, r.err = readCommandStream(r.ctx, r.scanner, kind)
				return r.first()
			}
			if geminiread.IsHeader(first) {
				r.journal, r.err = geminiread.ReadJournal(r.ctx, "", r.scanner)
				return r.first()
			}
			if len(first) > 0 && first[0] == '{' {
				key := bytes.TrimSpace(first[1:])
				switch {
				case bytes.HasPrefix(key, []byte(`"info"`)) && (bytes.Contains(first, []byte(`"ses_`)) || !json.Valid(first)):
					return r.document(first, false)
				case bytes.HasPrefix(key, []byte(`"sessionId"`)) && !json.Valid(first):
					return r.document(first, true)
				}
			}
		}
		entry, ok := r.decoder.decode(line)
		if !ok {
			continue
		}
		if entry.SessionID != "" {
			r.currentSessionID = entry.SessionID
		} else if r.currentSessionID != "" {
			entry.SessionID = r.currentSessionID
		}
		if keep, _ := r.usage.apply(&entry, r.decoder.codex); !keep {
			continue
		}
		return entry, true
	}
	r.err = r.scanner.Err()
	return Entry{}, false
}

func (r *Reader) document(first []byte, gemini bool) (Entry, bool) {
	var doc bytes.Buffer
	doc.Write(first)
	for r.scanner.Scan() {
		if err := r.ctx.Err(); err != nil {
			r.err = err
			return Entry{}, false
		}
		doc.WriteByte('\n')
		doc.Write(r.scanner.Bytes())
	}
	if r.err = r.scanner.Err(); r.err != nil {
		return Entry{}, false
	}
	if gemini {
		r.journal, r.err = geminiread.ReadSnapshot(r.ctx, "", doc.Bytes())
	} else {
		r.journal, r.err = opencoderead.ReadExport(r.ctx, doc.Bytes())
	}
	return r.first()
}

func (r *Reader) first() (Entry, bool) {
	if r.err != nil || len(r.journal) == 0 {
		return Entry{}, false
	}
	e := r.journal[0]
	r.journal = r.journal[1:]
	return e, true
}

// A lineDecoder tracks the tool calls of a native Antigravity stream.
type lineDecoder struct {
	ag          antigravityread.StepDecoder
	pi          piread.Decoder
	steps       int
	codex       bool // the last line was a native Codex envelope
	summaryOnly bool // skip persisted-output disk reads and unused raw clones
	fork        codexFork
}

func decodeEntryLine(line []byte) (Entry, bool) {
	var d lineDecoder
	return d.decode(line)
}

// decode decodes one JSONL line. A decoded entry has its spilled tool
// output resolved (see resolvePersistedOutput), which reads the sidecar file
// named by the line itself; making that an invariant of decoding is what keeps
// every reader — streaming, whole-file, and tailing — from silently rendering a
// two-kilobyte preview as if it were the whole result.
func (d *lineDecoder) decode(line []byte) (Entry, bool) {
	d.codex = false
	if len(line) == 0 {
		return Entry{}, false
	}
	if d.pi.Started() {
		entry, ok, err := d.pi.Decode(line)
		return entry, ok && err == nil
	}
	// Decode the outer object once, preserving native fields and the Codex
	// payload. Rollouts may interleave both formats, so dispatch per line.
	var decoded struct {
		Entry
		Payload   json.RawMessage `json:"payload"`
		Origin    json.RawMessage `json:"origin"`
		StepIndex *int            `json:"step_index"`
	}
	err := json.Unmarshal(line, &decoded)
	// Native pi headers use a numeric version. Unmarshal still sets Type
	// when converting that version to Entry.Version reports a type error.
	if decoded.Type == "session" {
		if entry, ok, err := d.pi.Decode(line); ok && err == nil {
			return entry, true
		}
	}
	if err != nil {
		if bytes.Contains(line, []byte(`"sessionID"`)) {
			return opencoderead.DecodeEvent(line)
		}
		return Entry{}, false
	}
	if decoded.StepIndex != nil && decoded.Type != "" && decoded.Antigravity == nil {
		e, err := d.ag.Decode(d.steps, line)
		if err != nil {
			return Entry{}, false
		}
		d.steps++
		return e, true
	}
	// Claude Code writes the origin either as a string or as an object
	// with a kind, including on task notifications delivered to a session.
	if raw := decoded.Origin; len(raw) > 0 {
		if raw[0] == '{' {
			decoded.Entry.OriginData = raw
			var origin struct{ Kind json.RawMessage }
			if err := json.Unmarshal(raw, &origin); err != nil {
				return Entry{}, false
			}
			raw = origin.Kind
			if len(raw) == 0 || raw[0] != '"' {
				raw = nil // An unfamiliar origin does not invalidate the message.
			}
		}
		if len(raw) > 0 && json.Unmarshal(raw, &decoded.Entry.Origin) != nil {
			return Entry{}, false
		}
	}
	if entry, isCodex, ok := codexread.DecodePayload(decoded.Type, decoded.Timestamp, decoded.Payload); isCodex {
		d.codex = true
		if ok {
			d.fork.mark(&entry)
		}
		return entry, ok
	}
	if !d.summaryOnly {
		// Preserve the extra fields of structured Claude control records. In
		// normalized JSONL Data already holds the original, so re-reading a
		// stream never wraps it in another copy of the same record.
		if len(decoded.Data) == 0 {
			switch decoded.Type {
			case "api-request", "api-request-shape", "data-flow-records", "data-flow-incomplete",
				"cost-state", "file-history-delta", "derived-from", "continued-in", "tools-used",
				"fork-context-ref", "started", "result", "failed":
				decoded.Data = bytes.Clone(line)
			}
		}
		resolvePersistedOutput(&decoded.Entry)
		fillVirtualResults(&decoded.Entry)
	}
	return decoded.Entry, true
}

// Entry returns the current entry.
func (r *Reader) Entry() Entry { return r.entry }

// Err returns any error from scanning.
func (r *Reader) Err() error { return r.err }

// ReadAll reads all entries from the reader.
func ReadAll(ctx context.Context, r io.Reader) ([]Entry, error) {
	var entries []Entry
	rd := NewReader(ctx, r)
	for rd.Next() {
		entries = append(entries, rd.Entry())
	}
	return entries, rd.Err()
}

// ReadFile reads a native session or normalized JSONL transcript.
// Append #nac:SESSION_ID to a NAC store, escaping the ID as a URL query value.
// Append #ses_ID to an OpenCode database path to select one session.
func ReadFile(ctx context.Context, path string) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch nativeSession(path) {
	case "nac":
		return nacread.ReadFile(ctx, path)
	case "otlp":
		return otelread.ReadFile(ctx, path)
	case "opencode":
		return opencoderead.ReadFile(ctx, path)
	case "pi":
		return piread.ReadFile(ctx, path)
	case "antigravity":
		return antigravityread.ReadFile(ctx, path)
	case "gemini":
		return geminiread.ReadFile(ctx, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ReadAll(ctx, f)
}

// ErrTailInvalid also reports file invalidation from [Tail.Poll]. Reset that
// Tail before polling again. For [ReadFileFrom], it reports an offset that cannot be
// safely tailed — the file is shorter than the offset (truncation or rewrite),
// or the offset does not sit just past a newline. Callers should fall back to a
// full [ReadFileWithOffset].
var ErrTailInvalid = errors.New("tail offset invalid; reparse from start")

// ReadFileFrom reads the entries appended to a JSONL file after the given byte
// offset, which must point just past a line terminator (or be 0). It returns
// the new complete entries and the byte offset just past the last complete line
// read. A trailing line without a final newline is treated as still being
// written: it is decoded and returned separately as partial (nil if absent or
// undecodable), but is not included in newOffset, so it is re-read once
// complete. Callers that cache by offset must store only entries and return
// entries+partial — folding partial into the cache would double-count it when
// the line later completes.
//
// A Codex token_count describes the preceding request. Without the
// earlier turn a tail read returns such counts unattributed. Use [Tail]
// to maintain model, usage, and session context across polls.
//
// OpenCode, Antigravity and Gemini CLI use companion files or rewrite
// earlier records. Offset zero returns a snapshot. Any other offset,
// a truncated file or an offset inside a line returns [ErrTailInvalid].
// In that case, reparse the session with [ReadFileWithOffset].
func ReadFileFrom(ctx context.Context, path string, offset int64) (entries []Entry, newOffset int64, partial *Entry, err error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, nil, err
	}
	if offset < 0 {
		return nil, 0, nil, ErrTailInvalid
	}
	switch snapshotFormat(path) {
	case "nac", "otlp", "opencode", "antigravity", "gemini", "claude", "codex":
		if offset != 0 {
			return nil, 0, nil, ErrTailInvalid
		}
		return ReadFileWithOffset(ctx, path)
	case "pi":
		entries, newOffset, err := piread.ReadFileFrom(ctx, path, offset)
		if errors.Is(err, piread.ErrTailInvalid) {
			return nil, 0, nil, ErrTailInvalid
		}
		return entries, newOffset, nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, nil, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, 0, nil, err
	}
	size := fi.Size()
	if offset > size {
		return nil, 0, nil, ErrTailInvalid // file shrank: truncation or rewrite.
	}
	if offset > 0 {
		// Confirm the offset sits just past a newline, so we start on a clean
		// line boundary rather than mid-line.
		var b [1]byte
		if _, err := f.ReadAt(b[:], offset-1); err != nil {
			return nil, 0, nil, err
		}
		if b[0] != '\n' {
			return nil, 0, nil, ErrTailInvalid
		}
	}
	if offset == size {
		return nil, offset, nil, nil
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, 0, nil, err
	}
	entries, consumed, partial, err := readComplete(ctx, f)
	if err != nil {
		return nil, 0, nil, err
	}
	return entries, offset + consumed, partial, nil
}

// ReadFileWithOffset reads all entries from a JSONL file and also returns the
// byte offset just past the last complete (newline-terminated) line, suitable
// for a later [ReadFileFrom]. A trailing line without a final newline is
// decoded and returned as partial (nil if absent or undecodable) but is not
// reflected in the offset, so it is re-read once completed. See [ReadFileFrom]
// for the caching contract on partial.
func ReadFileWithOffset(ctx context.Context, path string) (entries []Entry, offset int64, partial *Entry, err error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, nil, err
	}
	if snapshotFormat(path) != "" {
		entries, err := ReadFile(ctx, path)
		if err != nil {
			return nil, 0, nil, err
		}
		file := sessionSource(path)
		info, err := os.Stat(file)
		if err != nil {
			return nil, 0, nil, err
		}
		return entries, info.Size(), nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, nil, err
	}
	defer f.Close()
	return readComplete(ctx, f)
}

// readComplete scans r, decoding each complete newline-terminated line, and
// returns the decoded entries plus the number of bytes consumed up to and
// including the last newline. Bytes after the final newline (an unterminated
// trailing line) are not counted in consumed — so the offset always lands on a
// line boundary — but are decoded and returned as partial (nil if absent or
// undecodable), matching what [ReadFile]'s scanner yields for the final token.
// A partial is never folded into an earlier entry, even when it is a Codex
// token_count: the entries it would mutate are cached by callers that will
// re-read the line once it completes.
// A single line longer than [MaxLineSize] returns the entries decoded so far
// plus [bufio.ErrTooLong], exactly as [ReadFile] does, so all readers agree on
// which files are unparseable.
func readComplete(ctx context.Context, r io.Reader) (entries []Entry, consumed int64, partial *Entry, err error) {
	br := bufio.NewReaderSize(r, initialBufferSize)
	n := 0
	currentSessionID := ""
	var usage codexFold
	var decoder lineDecoder
	for {
		line, complete, readErr := readLine(br)
		if readErr != nil && readErr != io.EOF {
			// ErrTooLong (line content reached MaxLineSize) or an I/O error;
			// either way report it just as ReadFile's scanner would, with the
			// entries decoded so far.
			return entries, consumed, nil, readErr
		}
		if complete {
			consumed += int64(len(line)) + 1 // include the trailing newline.
			n++
			if n%256 == 0 {
				if cerr := ctx.Err(); cerr != nil {
					return entries, consumed, nil, cerr
				}
			}
			if entry, ok := decoder.decode(line); ok {
				if entry.SessionID != "" {
					currentSessionID = entry.SessionID
				} else if currentSessionID != "" {
					entry.SessionID = currentSessionID
				}
				if keep, _ := usage.apply(&entry, decoder.codex); keep {
					entries = append(entries, entry)
				}
			}
		} else if len(line) > 0 {
			// An unterminated final line: decode it for the returned set
			// (matching ReadFile) but leave it out of consumed so it is re-read
			// once a newline lands.
			if entry, ok := decoder.decode(line); ok {
				if entry.SessionID == "" {
					entry.SessionID = currentSessionID
				}
				usage.see(entry)
				partial = &entry
			}
		}
		if readErr == io.EOF {
			return entries, consumed, partial, nil
		}
	}
}

// readLine returns the next line from br without its trailing newline. complete
// reports whether the line was newline-terminated (false for an unterminated
// final line at EOF). It returns [bufio.ErrTooLong] when a single line's
// content reaches [MaxLineSize] — matching the bufio.Scanner cap [ReadFile]
// uses — so memory stays bounded even on a pathological multi-gigabyte line.
func readLine(br *bufio.Reader) (line []byte, complete bool, err error) {
	for {
		frag, e := br.ReadSlice('\n')
		if e == nil {
			if line == nil {
				return frag[:len(frag)-1], true, nil // common case: no fragment buffering.
			}
			line = append(line, frag[:len(frag)-1]...)
			if len(line) >= MaxLineSize {
				return nil, false, bufio.ErrTooLong
			}
			return line, true, nil
		}
		if e == bufio.ErrBufferFull {
			line = append(line, frag...)
			if len(line) >= MaxLineSize {
				return nil, false, bufio.ErrTooLong
			}
			continue
		}
		// e is io.EOF or an I/O error: frag holds the trailing unterminated bytes.
		line = append(line, frag...)
		if len(line) >= MaxLineSize {
			return nil, false, bufio.ErrTooLong
		}
		return line, false, e
	}
}

// ReadFileWithSubagents reads a session and merges entries from [ReadSubagents].
// Subagent entries are tagged with AgentID and IsSidechain=true.
// The merged result is sorted by timestamp. NAC episodes precede the final update.
func ReadFileWithSubagents(ctx context.Context, path string) ([]Entry, error) {
	entries, err := ReadFile(ctx, path)
	if err != nil {
		return nil, err
	}
	subs, err := readSubagents(ctx, path, entries)
	if err != nil {
		return entries, err
	}
	if nacread.IsSessionPath(path) {
		if len(subs) == 0 {
			return entries, nil
		}
		updated := entries[len(entries)-1]
		entries = append(entries[:len(entries)-1], subs...)
		return append(entries, updated), nil
	}
	entries = append(entries, subs...)
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].Timestamp.Before(entries[j].Timestamp)
	})
	return entries, nil
}

// ReadSubagents reads direct Antigravity, OpenCode, Gemini CLI and Codex children and
// Claude subagent and workflow files, excluding compaction agents and
// inherited history. Each entry is tagged with AgentID and IsSidechain.
// It returns no entries if there are no child transcripts.
func ReadSubagents(ctx context.Context, path string) ([]Entry, error) {
	return readSubagents(ctx, path, nil)
}

func readSubagents(ctx context.Context, path string, parent []Entry) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if nacread.IsSessionPath(path) {
		return nacread.ReadEpisodes(ctx, path)
	}
	var children []Subagent
	var err error
	if antigravityread.IsSessionPath(path) {
		children, err = antigravitySubagents(ctx, path, parent)
	} else if opencoderead.IsSessionPath(path) {
		children, err = openCodeSubagents(ctx, path)
	} else if geminiread.IsSessionPath(path) {
		if parent == nil {
			parent, err = ReadFile(ctx, path)
			if err != nil {
				return nil, err
			}
		}
		children, err = geminiSubagents(ctx, path, parent)
	} else {
		// Codex rollouts can be copied outside a sessions tree, where
		// there is no root in which to look for related threads.
		var meta Entry
		if filepath.Ext(path) == ".jsonl" {
			abs, err := filepath.Abs(path)
			if err != nil {
				return nil, err
			}
			if strings.Contains(filepath.ToSlash(abs), "/sessions/") {
				meta, err = codexHeader(path)
				if err != nil {
					return nil, err
				}
			}
		}
		if meta.SessionID != "" {
			children, err = codexSubagents(ctx, path, meta.SessionID)
		} else {
			children, err = claudeSubagents(ctx, path, nil, false)
		}
	}
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for _, child := range children {
		entries = append(entries, child.Entries...)
	}
	return entries, nil
}

// SessionSummary holds summarized metadata for a session file.
// GitBranch is the branch recorded in the session entries; the embedded
// GitContext fields are left empty by summarization. Callers can populate them
// with ccgit.ResolveGitContext using the latest CWD.
type SessionSummary struct {
	SessionID    string   `json:"session_id"`
	File         string   `json:"file"`
	Project      string   `json:"project"`
	CWD          string   `json:"cwd,omitempty"`
	DistinctCWDs []string `json:"distinct_cwds,omitempty"`
	GitBranch    string   `json:"git_branch,omitempty"`
	ccgit.GitContext
	Version      string    `json:"version,omitempty"`
	Slug         string    `json:"slug,omitempty"`
	Model        string    `json:"model,omitempty"`         // last observed assistant model
	ModelHistory []string  `json:"model_history,omitempty"` // in order, including returns to a previous model
	FirstTime    time.Time `json:"first_time"`
	LastTime     time.Time `json:"last_time"`
	UserMessages int       `json:"user_messages"`
	AsstMessages int       `json:"asst_messages"`
	ToolUses     int       `json:"tool_uses"`
	TotalLines   int       `json:"total_lines"`
	Compactions  int       `json:"compactions,omitempty"`
	FirstPrompt  string    `json:"first_prompt,omitempty"`
	CustomTitle  string    `json:"custom_title,omitempty"`
	TeamName     string    `json:"team_name,omitempty"`  // agent team or Antigravity swarm ID
	AgentName    string    `json:"agent_name,omitempty"` // team member name; empty for the lead
}

// Summarize builds a SessionSummary from entries without running git.
// To include local git metadata, assign ccgit.ResolveGitContext(s.CWD)
// to the returned summary's GitContext, handling the error as appropriate.
func Summarize(file string, entries []Entry) SessionSummary {
	return summarize(file, entries, nil)
}

func summarize(file string, entries []Entry, t *ccredact.Transcript) SessionSummary {
	sum := newSummarizer(file)
	sum.transcript = t
	for _, e := range entries {
		sum.add(e)
	}
	return sum.s
}

// SummarizeFile summarizes a session, streaming entries when possible.
// It yields the same result as [ReadFile] followed by [Summarize].
func SummarizeFile(ctx context.Context, path string) (SessionSummary, error) {
	return summarizeFile(ctx, path, nil)
}

func summarizeFile(ctx context.Context, path string, t *ccredact.Transcript) (SessionSummary, error) {
	if nativeSession(path) != "" {
		entries, err := ReadFile(ctx, path)
		if err != nil {
			return SessionSummary{}, err
		}
		return summarize(path, entries, t), nil
	}
	f, err := os.Open(path)
	if err != nil {
		return SessionSummary{}, err
	}
	defer f.Close()
	sum := newSummarizer(path)
	sum.transcript = t
	reader := NewReader(ctx, f)
	reader.decoder.summaryOnly = true
	for reader.Next() {
		sum.add(reader.Entry())
	}
	if err := reader.Err(); err != nil {
		return SessionSummary{}, err
	}
	return sum.s, nil
}

// summarizeFileTail folds the appended byte range [startOffset, endOffset) of f
// into prev. Callers must ensure startOffset sits on a newline boundary and the
// file prefix has not changed.
func summarizeFileTail(ctx context.Context, f *os.File, prev SessionSummary, startOffset, endOffset int64) (SessionSummary, error) {
	if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
		return SessionSummary{}, err
	}
	sum := newSummarizerFrom(prev)
	reader := NewReader(ctx, io.LimitReader(f, endOffset-startOffset))
	reader.decoder.summaryOnly = true
	reader.currentSessionID = prev.SessionID
	for reader.Next() {
		sum.add(reader.Entry())
	}
	if err := reader.Err(); err != nil {
		return SessionSummary{}, err
	}
	return sum.s, nil
}

// summarizer folds entries into a SessionSummary incrementally.
type summarizer struct {
	s                 SessionSummary
	seenCWDs          map[string]bool
	primary, children bool
	transcript        *ccredact.Transcript // protects the first prompt before truncation
}

func newSummarizer(file string) *summarizer {
	return &summarizer{s: SessionSummary{File: file}, seenCWDs: map[string]bool{}}
}

func newSummarizerFrom(s SessionSummary) *summarizer {
	seen := make(map[string]bool, len(s.DistinctCWDs))
	for _, cwd := range s.DistinctCWDs {
		seen[cwd] = true
	}
	return &summarizer{
		s:        s,
		seenCWDs: seen,
		primary:  s.SessionID != "",
	}
}

func (sum *summarizer) add(e Entry) {
	s, seenCWDs := &sum.s, sum.seenCWDs
	if s.Model == "" && e.Source == "nac" && e.Type == "session_meta" {
		var metadata struct {
			Model string `json:"model"`
		}
		if json.Unmarshal(e.Data, &metadata) == nil {
			s.Model = metadata.Model
		}
	}
	s.TotalLines++
	if e.Inherited {
		return
	}
	// In a merged transcript the parent owns the session summary. A
	// standalone worker file may consist entirely of sidechain entries.
	// Its identity is provisional until a primary conversation appears.
	side := e.IsSidechain && e.AgentID != ""
	if side {
		sum.children = true
	} else if !sum.primary && (e.Message != nil || e.Subtype == "session_meta") {
		if sum.children {
			s.SessionID, s.AgentName, s.Model, s.FirstPrompt = "", "", "", ""
			s.ModelHistory = nil
			s.CWD, s.GitBranch, s.Slug, s.Version, s.CustomTitle = "", "", "", "", ""
		}
		sum.primary = true
	}
	child := side && sum.primary
	if !child && e.SessionID != "" && s.SessionID == "" {
		s.SessionID = e.SessionID
	}
	if !child && e.Version != "" && s.Version == "" {
		s.Version = e.Version
	}
	if e.CWD != "" {
		if !child {
			s.CWD = e.CWD
		}
		if !seenCWDs[e.CWD] {
			seenCWDs[e.CWD] = true
			s.DistinctCWDs = append(s.DistinctCWDs, e.CWD)
		}
	}
	if !child && e.GitBranch != "" && s.GitBranch == "" {
		s.GitBranch = e.GitBranch
	}
	if !child && e.Slug != "" && s.Slug == "" {
		s.Slug = e.Slug
	}
	if e.TeamName != "" && s.TeamName == "" {
		s.TeamName = e.TeamName
	}
	if !child && e.AgentName != "" && s.AgentName == "" {
		s.AgentName = e.AgentName
	}
	if !e.Timestamp.IsZero() {
		if s.FirstTime.IsZero() {
			s.FirstTime = e.Timestamp
		}
		s.LastTime = e.Timestamp
	}
	if !child && e.Type == "custom-title" && e.CustomTitle != "" {
		s.CustomTitle = e.CustomTitle
	}
	if e.Type == "system" && e.Subtype == "compact_boundary" {
		s.Compactions++
	}
	redactedCandidate := false
	if e.Message != nil && !e.IsCompactSummary && e.Type != "api-request-blob" {
		switch e.Message.Role {
		case "user":
			if len(e.Message.Content) > 0 && e.Message.Content[0] != '"' &&
				bytes.Contains(e.Message.Content, []byte(`"tool_result"`)) &&
				e.Message.IsToolResultOnly() {
				break
			}
			s.UserMessages++
			if !child && s.FirstPrompt == "" && !e.IsMeta && !IsHarnessPreamble(e.Message.TextContent()) {
				if sum.transcript != nil {
					redactedCandidate = true
					projected, err := indexredact.Entry(sum.transcript, e)
					if err != nil {
						s.FirstPrompt = "[redacted:withheld]"
					} else {
						s.FirstPrompt = collapseWhitespace(projected.Message.TextContent(), 200)
					}
				} else {
					s.FirstPrompt = collapseWhitespace(e.Message.TextContent(), 200)
				}
			}
		case "assistant":
			// A virtual entry records a tool call made from a code-mode
			// script; it is not a message the model wrote.
			if !e.IsVirtual {
				s.AsstMessages++
				model := e.Message.Model
				if !child && model != "" && model != "<synthetic>" && !e.IsAPIErrorMessage && model != s.Model {
					s.Model = model
					s.ModelHistory = append(s.ModelHistory, model)
				}
			}
			// Count tool uses.
			if bytes.Contains(e.Message.Content, []byte(`"tool_use"`)) {
				var blocks []ContentBlock
				if json.Unmarshal(e.Message.Content, &blocks) == nil {
					for _, b := range blocks {
						if b.Type == "tool_use" {
							s.ToolUses++
						}
					}
				}
			}
		}
	}
	if sum.transcript != nil && s.FirstPrompt == "" && !redactedCandidate {
		indexredact.ObserveEntry(sum.transcript, e)
	}
}

// ExtractText pulls the first text content from a message content field.
func ExtractText(raw json.RawMessage) string {
	return collapseWhitespace(ExtractAnyText(raw), 200)
}

func collapseWhitespace(s string, max int) string {
	s = strings.TrimSpace(s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}

// FindSessionFiles finds session files under ~/.claude/projects/,
// ~/.gemini/projects/, ~/.codex/sessions/, and opencode storage. It excludes subagent files,
// filters by modification time, and stops early when ctx is canceled.
func FindSessionFiles(ctx context.Context, since time.Duration, project string) ([]string, error) {
	ch, err := ccpaths.ClaudeHome()
	if err != nil {
		return nil, err
	}
	gh, _ := ccpaths.GeminiHome()
	xh, _ := ccpaths.CodexHome()
	oh, _ := ccpaths.OpenCodeHome()
	piRoot, _ := ccpaths.SessionsRoot("pi")

	cutoff := time.Now().Add(-since)
	var files []string

	type rootDir struct {
		path string
		kind string
	}

	dirs := []rootDir{{path: filepath.Join(ch, "projects"), kind: "claude"}}
	if gh != "" {
		dirs = append(dirs, rootDir{path: filepath.Join(gh, "projects"), kind: "gemini"})
		dirs = append(dirs, rootDir{path: filepath.Join(gh, "tmp"), kind: "gemini-cli"})
	}
	if xh != "" {
		dirs = append(dirs, rootDir{path: filepath.Join(xh, "sessions"), kind: "codex"})
	}
	if oh != "" {
		sessions, err := opencoderead.Discover(ctx, oh, cutoff)
		if err != nil {
			return nil, err
		}
		for _, s := range sessions {
			if s.ParentID == "" && openCodeProject(ctx, s, project) {
				files = append(files, s.SourcePath)
			}
		}
	}
	if piRoot != "" {
		dirs = append(dirs, rootDir{path: piRoot, kind: "pi"})
	}
	antigravityRoots, _ := antigravitySessionRoots()
	for _, root := range antigravityRoots {
		dirs = append(dirs, rootDir{path: root, kind: "antigravity"})
	}

	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if dir.kind == "gemini-cli" {
			query := strings.ToLower(project)
			err := walkGeminiCLI(ctx, dir.path, cutoff, func(path string, _ time.Time) {
				rel, _ := filepath.Rel(dir.path, path)
				if strings.Contains(strings.ToLower(rel), query) {
					files = append(files, path)
				}
			})
			if err != nil {
				return nil, err
			}
			continue
		}
		err := filepath.Walk(dir.path, func(path string, info os.FileInfo, err error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err != nil {
				return nil
			}
			if info.IsDir() && info.Name() == "subagents" {
				return filepath.SkipDir
			}
			if dir.kind == "antigravity" {
				if antigravityread.IsSessionPath(path) {
					mod := info.ModTime()
					if info.IsDir() {
						// The directory's mtime goes stale: appending to the
						// nested transcript only touches its own parent.
						if _, st := antigravityread.TranscriptFile(path); st != nil {
							mod = st.ModTime()
						}
					}
					if mod.Before(cutoff) {
						if info.IsDir() {
							return filepath.SkipDir
						}
						return nil
					}
					if project != "" {
						q := strings.ToLower(project)
						targetDir := path
						if !info.IsDir() {
							targetDir = filepath.Dir(filepath.Dir(filepath.Dir(path)))
						}
						if !antigravityPathMatchesProject(ctx, targetDir, q) {
							if info.IsDir() {
								return filepath.SkipDir
							}
							return nil
						}
					}
					files = append(files, path)
					if info.IsDir() {
						return filepath.SkipDir
					}
				}
				return nil
			}
			if !strings.HasSuffix(path, ".jsonl") {
				return nil
			}
			mod := info.ModTime()
			if mod.Before(cutoff) {
				return nil
			}
			if project != "" {
				q := strings.ToLower(project)
				switch dir.kind {
				case "codex":
					if !codexPathMatchesProject(ctx, path, q) {
						return nil
					}
				case "pi":
					if !piPathMatchesProject(ctx, path, q) {
						return nil
					}
				default:
					rel, _ := filepath.Rel(dir.path, path)
					if !strings.Contains(strings.ToLower(rel), q) {
						return nil
					}
				}
			}
			files = append(files, path)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	nac, err := nacSessionFiles(ctx, cutoff, project)
	if err != nil {
		return nil, err
	}
	files = append(files, nac...)
	return files, nil
}

// walkGeminiCLI visits chat files modified at or after cutoff.
func walkGeminiCLI(ctx context.Context, root string, cutoff time.Time, visit func(string, time.Time)) error {
	return filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err != nil {
			return nil
		}
		if info.IsDir() {
			if info.Name() == "subagents" || filepath.Base(filepath.Dir(path)) == "chats" {
				return filepath.SkipDir
			}
			return nil
		}
		if geminiread.IsSessionPath(path) && !geminiread.Superseded(path) && !info.ModTime().Before(cutoff) {
			visit(path, info.ModTime())
		}
		return nil
	})
}

// cwdPathMatchesProject matches a session against a project query for formats
// (codex, opencode, pi) whose on-disk directory encodes the cwd lossily, so the
// session's own cwd is authoritative and the encoded path is only a fallback.
// extra, when non-nil, contributes additional per-entry strings to match (e.g.
// opencode's custom title).
func cwdPathMatchesProject(ctx context.Context, path, query string, extra func(Entry) string) bool {
	if query == "" {
		return true
	}
	entries, err := ReadFile(ctx, path)
	if err != nil {
		return strings.Contains(strings.ToLower(path), query)
	}
	for _, e := range entries {
		if e.CWD != "" && strings.Contains(strings.ToLower(e.CWD), query) {
			return true
		}
		if extra != nil {
			if s := extra(e); s != "" && strings.Contains(strings.ToLower(s), query) {
				return true
			}
		}
	}
	return strings.Contains(strings.ToLower(path), query)
}

func openCodeProject(ctx context.Context, s opencoderead.Session, project string) bool {
	q := strings.ToLower(project)
	if q == "" || strings.Contains(strings.ToLower(s.Directory), q) || strings.Contains(strings.ToLower(s.Title), q) {
		return true
	}
	return cwdPathMatchesProject(ctx, s.SourcePath, q, func(e Entry) string { return e.CustomTitle })
}

func codexPathMatchesProject(ctx context.Context, path, query string) bool {
	return cwdPathMatchesProject(ctx, path, query, nil)
}

func piPathMatchesProject(ctx context.Context, path, query string) bool {
	return cwdPathMatchesProject(ctx, path, query, nil)
}

func antigravityPathMatchesProject(ctx context.Context, path, query string) bool {
	return cwdPathMatchesProject(ctx, path, query, nil)
}

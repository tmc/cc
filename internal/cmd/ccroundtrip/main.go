package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/antigravityread"
	"github.com/tmc/cc/internal/geminiread"
	"github.com/tmc/cc/internal/nacread"
	"github.com/tmc/cc/internal/opencoderead"
)

type report struct {
	Path                string   `json:"path"`
	Harness             string   `json:"harness"`
	Entries             int      `json:"entries"`
	Native              bool     `json:"native_verified,omitempty"`
	NativeRecords       int      `json:"native_records,omitempty"`
	ToolUses            int      `json:"tool_uses"`
	ToolResults         int      `json:"tool_results"`
	Inherited           int      `json:"inherited_entries,omitempty"`
	InlineOutcomes      int      `json:"inline_outcomes,omitempty"`
	InvalidRows         int      `json:"invalid_rows,omitempty"`
	FirstInvalid        int      `json:"first_invalid_row,omitempty"`
	RestoredOutputs     int      `json:"restored_outputs,omitempty"`
	MissingOutputs      int      `json:"missing_outputs,omitempty"`
	DanglingUses        int      `json:"dangling_uses"`
	OrphanResults       int      `json:"orphan_results"`
	TruncatedFields     int      `json:"truncated_fields,omitempty"`
	ModelHistory        []string `json:"model_history,omitempty"`
	Member              string   `json:"member,omitempty"`
	BoardPosts          int      `json:"board_posts,omitempty"`
	Deliveries          int      `json:"deliveries,omitempty"`
	InheritedDeliveries int      `json:"inherited_deliveries,omitempty"`
	BoardActions        int      `json:"board_actions,omitempty"`
	BoardReminders      int      `json:"board_reminders,omitempty"`
	RosterActions       int      `json:"roster_actions,omitempty"`
	SubagentCalls       int      `json:"subagent_calls,omitempty"`
	DirectSends         int      `json:"direct_sends,omitempty"`
	StatusQueries       int      `json:"status_queries,omitempty"`
	PlanWrites          int      `json:"plan_writes,omitempty"`
	ModelEvents         int      `json:"model_events,omitempty"`
	CompanionError      string   `json:"companion_error,omitempty"`
	ChunkStreams        int      `json:"chunk_streams,omitempty"`
	ChunkError          string   `json:"chunk_error,omitempty"`
	Error               string   `json:"error,omitempty"`
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "ccroundtrip: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("ccroundtrip", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonOutput := fs.Bool("json", false, "print reports as JSON")
	strict := fs.Bool("strict", false, "fail on incomplete inputs, unpaired tools, or divergent companions")
	native := fs.Bool("native", false, "retain and check original records for saved sessions too")
	swarm := fs.Bool("swarm", false, "check the board, inboxes and every member transcript")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("usage: ccroundtrip [-json] [-native] [-strict] [-swarm] path ...")
	}

	var reports []report
	if *swarm {
		for _, target := range fs.Args() {
			reports = append(reports, checkSwarm(ctx, target, *strict, *native)...)
		}
	} else {
		paths, err := sessionFiles(ctx, fs.Args())
		if err != nil {
			return err
		}
		for _, path := range paths {
			if err := ctx.Err(); err != nil {
				return err
			}
			reports = append(reports, checkFile(ctx, path, *strict, *native))
		}
	}
	if len(reports) == 0 {
		return errors.New("no session files found")
	}
	failed := false
	for _, r := range reports {
		if r.Error != "" || *strict && (r.CompanionError != "" || r.ChunkError != "") {
			failed = true
		}
	}
	if *jsonOutput {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(reports); err != nil {
			return err
		}
	} else {
		for _, r := range reports {
			if r.Error != "" {
				fmt.Fprintf(stdout, "FAIL %s: %s\n", r.Path, r.Error)
				continue
			}
			status := "ok"
			if *strict && (r.CompanionError != "" || r.ChunkError != "") {
				status = "FAIL"
			}
			fmt.Fprintf(stdout, "%s %s harness=%s entries=%d tools=%d results=%d dangling=%d orphan=%d",
				status, r.Path, r.Harness, r.Entries, r.ToolUses, r.ToolResults, r.DanglingUses, r.OrphanResults)
			if r.Native {
				fmt.Fprintf(stdout, " native=verified records=%d", r.NativeRecords)
			}
			if r.Inherited > 0 {
				fmt.Fprintf(stdout, " inherited=%d", r.Inherited)
			}
			if r.TruncatedFields > 0 {
				fmt.Fprintf(stdout, " truncated=%d", r.TruncatedFields)
			}
			if r.InlineOutcomes > 0 {
				fmt.Fprintf(stdout, " inline=%d", r.InlineOutcomes)
			}
			if r.InvalidRows > 0 {
				fmt.Fprintf(stdout, " invalid_rows=%d first=%d", r.InvalidRows, r.FirstInvalid)
			}
			if r.RestoredOutputs > 0 || r.MissingOutputs > 0 {
				fmt.Fprintf(stdout, " restored=%d missing=%d", r.RestoredOutputs, r.MissingOutputs)
			}
			if len(r.ModelHistory) > 0 {
				fmt.Fprintf(stdout, " models=%s", strings.Join(r.ModelHistory, "→"))
			}
			if r.Member != "" {
				fmt.Fprintf(stdout, " member=%s board=%d deliveries=%d actions=%d reminders=%d roster=%d direct=%d status=%d plans=%d model_events=%d",
					r.Member, r.BoardPosts, r.Deliveries, r.BoardActions, r.BoardReminders, r.RosterActions, r.DirectSends, r.StatusQueries, r.PlanWrites, r.ModelEvents)
			}
			if r.InheritedDeliveries > 0 {
				fmt.Fprintf(stdout, " inherited_deliveries=%d", r.InheritedDeliveries)
			}
			if r.ChunkStreams > 0 {
				fmt.Fprintf(stdout, " chunk_streams=%d", r.ChunkStreams)
			}
			if r.ChunkError != "" {
				fmt.Fprintf(stdout, " chunks=%q", r.ChunkError)
			}
			if r.CompanionError != "" {
				fmt.Fprintf(stdout, " companion=%q", r.CompanionError)
			}
			fmt.Fprintln(stdout)
		}
	}
	if failed {
		return errors.New("one or more histories failed")
	}
	return nil
}

func sessionFiles(ctx context.Context, args []string) ([]string, error) {
	seen := make(map[string]bool)
	var paths []string
	add := func(path string) {
		path = filepath.Clean(path)
		if !seen[path] {
			seen[path] = true
			paths = append(paths, path)
		}
	}
	addDatabase := func(file string) error {
		sessions, err := opencoderead.DatabaseSessions(ctx, file)
		if err != nil {
			return err
		}
		for _, s := range sessions {
			add(file + "#" + s.ID)
		}
		return nil
	}
	for _, arg := range args {
		if nacread.IsSessionPath(arg) {
			add(arg)
			continue
		}
		file, id, db := opencoderead.DatabasePath(arg)
		if db && id == "" {
			if err := addDatabase(file); err != nil {
				return nil, err
			}
			continue
		}
		info, err := os.Stat(file)
		if err != nil {
			return nil, err
		}
		if dir := antigravityread.ChunkDir(arg); dir != "" {
			add(dir)
			continue
		}
		if !info.IsDir() {
			add(arg)
			continue
		}
		err = filepath.WalkDir(arg, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if dir := antigravityread.ChunkDir(path); dir != "" {
					preferred, _ := antigravityread.TranscriptFile(antigravityread.SessionDir(dir))
					if preferred == "" || antigravityread.ChunkDir(preferred) == dir {
						add(dir)
					}
					return filepath.SkipDir
				}
				return nil
			}
			if file, _, ok := opencoderead.DatabasePath(path); ok {
				return addDatabase(file)
			}
			if geminiread.IsSessionPath(path) && geminiread.Superseded(path) {
				return nil
			}
			if geminiread.IsSessionPath(path) || opencoderead.IsSessionPath(path) {
				add(path)
				return nil
			}
			if filepath.Ext(path) != ".jsonl" && filepath.Ext(path) != ".ndjson" {
				return nil
			}
			if strings.Contains(filepath.ToSlash(path), ".system_generated/") && !antigravityread.IsSessionPath(path) {
				return nil
			}
			if entry.Name() == "board.jsonl" || entry.Name() == "history.jsonl" || strings.HasSuffix(entry.Name(), ".journal.jsonl") {
				return nil
			}
			if entry.Name() == "transcript.jsonl" {
				full := filepath.Join(filepath.Dir(path), "transcript_full.jsonl")
				if _, err := os.Stat(full); err == nil {
					return nil
				}
			}
			add(path)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(paths)
	return paths, nil
}

func checkFile(ctx context.Context, path string, strict, native bool) report {
	r := report{Path: path, Harness: cc.Harness(path)}
	read := cc.ReadFile
	if native {
		read = cc.ReadFileWithNative
	}
	entries, err := read(ctx, path)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	nativeSteps := antigravityread.IsSessionPath(path)
	if !nativeSteps && (filepath.Ext(path) == ".jsonl" || filepath.Ext(path) == ".ndjson") {
		if err := r.checkRows(ctx); err != nil {
			r.Error = err.Error()
			return r
		}
	}
	if len(entries) == 0 {
		r.Error = "decoded no entries"
		return r
	}
	r.Entries = len(entries)
	// A normalized export may live outside its harness home. Its source
	// identifies the harness, but does not imply that sidecars exist.
	if r.Harness == "unknown" && entries[0].Native != nil {
		r.Harness = entries[0].Native.Harness
	}
	if r.Harness == "unknown" {
		first := entries[0]
		switch first.Source {
		case "pi", "gemini", "opencode", "antigravity", "claude", "codex":
			r.Harness = first.Source
		default:
			if first.Type == "system" && first.Subtype == "session_meta" {
				r.Harness = "codex"
			}
		}
	}

	r.ModelHistory = cc.Summarize(path, entries).ModelHistory
	if err := checkNormalized(ctx, entries); err != nil {
		r.Error = err.Error()
		return r
	}
	switch err := checkNative(ctx, entries); {
	case err == nil:
		r.Native = true
		switch {
		case entries[0].Native != nil:
			for _, e := range entries {
				r.NativeRecords += len(e.Native.Rows)
			}
		case entries[0].Source == "opencode" && entries[0].Subtype == "session_meta":
			r.NativeRecords = 1 // a session export is one JSON document
		default:
			r.NativeRecords = len(entries)
		}
	case native || !errors.Is(err, cc.ErrNoNative):
		r.Error = err.Error()
		return r
	}
	if nativeSteps {
		r.ChunkStreams, r.ChunkError = checkChunks(ctx, path)
		r.TruncatedFields, r.CompanionError, err = checkAntigravity(ctx, path, entries)
		if err != nil {
			r.Error = err.Error()
			return r
		}
	}
	uses := make(map[string]int)
	results := make(map[string]int)
	for _, entry := range entries {
		if entry.Inherited {
			r.Inherited++
		}
		if a := entry.Antigravity; a != nil && a.OutputURI != "" {
			if a.OutputRestored {
				r.RestoredOutputs++
			} else {
				r.MissingOutputs++
			}
		}
		// Request blobs copy earlier messages into Claude's API history.
		// They round-trip above but are not additional tool executions.
		if entry.Message == nil || entry.Type == "api-request-blob" {
			continue
		}
		for _, block := range entry.Message.ContentBlocks() {
			switch block.Type {
			case "tool_use":
				r.ToolUses++
				// Codex reports web searches as a single item, often
				// without an id or a separate tool output.
				if entry.Source == "codex" && entry.Subtype == "web_search_call" {
					switch block.Status {
					case "completed", "failed", "cancelled", "canceled":
						r.InlineOutcomes++
					default:
						r.DanglingUses++
					}
					continue
				}
				uses[block.ID]++
			case "tool_result":
				r.ToolResults++
				results[block.ToolUseID]++
			}
		}
	}
	for id, count := range uses {
		if id == "" || count > 1 {
			r.Error = fmt.Sprintf("tool use ID %q occurs %d times", id, count)
			return r
		}
		if results[id] == 0 {
			r.DanglingUses++
		}
	}
	for id := range results {
		if id == "" || uses[id] == 0 {
			r.OrphanResults++
		}
	}
	if strict {
		var problems []string
		if r.InvalidRows != 0 {
			problems = append(problems, fmt.Sprintf("%d invalid JSONL rows starting at line %d", r.InvalidRows, r.FirstInvalid))
		}
		if r.MissingOutputs != 0 {
			problems = append(problems, fmt.Sprintf("%d unrestored step outputs", r.MissingOutputs))
		}
		if r.DanglingUses > 0 || r.OrphanResults > 0 {
			problems = append(problems, fmt.Sprintf("tool references: %d dangling uses, %d orphan results", r.DanglingUses, r.OrphanResults))
		}
		r.Error = strings.Join(problems, ", ")
	}

	return r
}

// The reader tolerates malformed or partially written lines. A successful
// round trip of the remaining rows must not hide source damage.
func (r *report) checkRows(ctx context.Context) error {
	f, err := os.Open(r.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), cc.MaxLineSize)
	for i := 1; sc.Scan(); i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) > 0 && (line[0] != '{' || !json.Valid(line)) {
			r.InvalidRows++
			if r.FirstInvalid == 0 {
				r.FirstInvalid = i
			}
		}
	}
	return sc.Err()
}

// Reconstitute the native JSON from the entries, then check the native
// decoder too. A normalized round trip alone would miss a dropped part.
func checkNative(ctx context.Context, entries []cc.Entry) error {
	r, w := io.Pipe()
	defer r.Close()
	go func() { w.CloseWithError(cc.WriteNative(w, entries)) }()
	if entries[0].Native != nil {
		return checkRecords(ctx, r, entries)
	}
	return checkReader(ctx, r, entries, entries[0].Source)
}

// Sidecars and roster membership depend on the original path. Check the
// restored records themselves, including all updates folded into entries.
func checkRecords(ctx context.Context, r io.Reader, entries []cc.Entry) error {
	dec := json.NewDecoder(r)
	n := 0
	for _, e := range entries {
		for _, row := range e.Native.Rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			n++
			var got json.RawMessage
			if err := dec.Decode(&got); err != nil {
				return fmt.Errorf("native record %d: %w", n, err)
			}
			if !equalJSON(row, got) {
				return fmt.Errorf("native record %d changed", n)
			}
		}
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return fmt.Errorf("unexpected data after native record %d", n)
	}
	return nil
}

// Stream the encoded entries through the same reader used by cccat.
// Some live histories are hundreds of megabytes before normalization.
func checkNormalized(ctx context.Context, entries []cc.Entry) error {
	r, w := io.Pipe()
	defer r.Close()
	go func() {
		enc := json.NewEncoder(w)
		for i := range entries {
			if err := enc.Encode(&entries[i]); err != nil {
				w.CloseWithError(fmt.Errorf("encode entry %d: %w", i, err))
				return
			}
		}
		w.Close()
	}()
	return checkReader(ctx, r, entries, "normalized")
}

func checkReader(ctx context.Context, r io.Reader, entries []cc.Entry, kind string) error {
	rd := cc.NewReader(ctx, r)
	n := 0
	for rd.Next() {
		if n >= len(entries) || !equalNormalized(entries[n], rd.Entry()) {
			return fmt.Errorf("%s entry %d changed", kind, n)
		}
		n++
	}
	if err := rd.Err(); err != nil {
		return fmt.Errorf("decode %s history: %w", kind, err)
	}
	if n != len(entries) {
		return fmt.Errorf("%s entry count = %d, want %d", kind, n, len(entries))
	}
	return nil
}

var (
	rawMessageType = reflect.TypeOf(json.RawMessage(nil))
	timeType       = reflect.TypeOf(time.Time{})
)

// equalNormalized compares normalized entries while treating RawMessage
// values as JSON rather than as their original byte spelling. Encoding may
// legitimately rewrite insignificant whitespace or escapes such as "<" and
// "\u003c".
func equalNormalized(a, b cc.Entry) bool {
	return equalValue(reflect.ValueOf(a), reflect.ValueOf(b))
}

func equalValue(a, b reflect.Value) bool {
	if !a.IsValid() || !b.IsValid() {
		return a.IsValid() == b.IsValid()
	}
	if a.Type() != b.Type() {
		return false
	}
	if a.Type() == rawMessageType {
		return equalJSON(a.Bytes(), b.Bytes())
	}

	switch a.Kind() {
	case reflect.Interface, reflect.Pointer:
		if a.IsNil() || b.IsNil() {
			return a.IsNil() == b.IsNil()
		}
		return equalValue(a.Elem(), b.Elem())
	case reflect.Struct:
		if a.Type() == timeType {
			return a.Interface().(time.Time).Equal(b.Interface().(time.Time))
		}
		for i := 0; i < a.NumField(); i++ {
			if !equalValue(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	case reflect.Slice, reflect.Array:
		if a.Kind() == reflect.Slice && (a.IsNil() != b.IsNil()) {
			return false
		}
		if a.Len() != b.Len() {
			return false
		}
		for i := 0; i < a.Len(); i++ {
			if !equalValue(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	case reflect.Map:
		if a.IsNil() != b.IsNil() || a.Len() != b.Len() {
			return false
		}
		for _, key := range a.MapKeys() {
			bv := b.MapIndex(key)
			if !bv.IsValid() || !equalValue(a.MapIndex(key), bv) {
				return false
			}
		}
		return true
	default:
		return a.Equal(b)
	}
}

func equalJSON(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if a == nil || b == nil || !json.Valid(a) || !json.Valid(b) {
		return false
	}
	var av, bv any
	decode := func(data []byte, v *any) error {
		d := json.NewDecoder(bytes.NewReader(data))
		d.UseNumber()
		return d.Decode(v)
	}
	if decode(a, &av) != nil || decode(b, &bv) != nil {
		return false
	}
	return reflect.DeepEqual(av, bv)
}

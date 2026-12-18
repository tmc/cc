package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/trajectory"
)

// The fixture is synthetic. Every request body is written in canonical form
// (sorted keys, no spaces), so a rebuilt body must match it byte for byte.
const (
	fxSession = "0198a6c4-0000-7000-8000-00000000c0de"
	fxAccount = "0198a6c4-0000-7000-8000-0000000acc75"

	fxSysA     = `{"cache_control":{"type":"ephemeral"},"text":"You are a coding agent.","type":"text"}`
	fxSysB     = `{"text":"cwd: /work","type":"text"}`
	fxToolRead = `{"description":"Read a file","input_schema":{"properties":{"path":{"type":"string"}},"type":"object"},"name":"Read"}`
	fxToolEdit = `{"cache_control":{"type":"ephemeral"},"description":"Edit a file","input_schema":{"properties":{},"type":"object"},"name":"Edit"}`

	fxUser1       = `{"content":"fix the bug in a.go and b.go","role":"user"}`
	fxUser1Edited = `{"content":"fix the bug in a.go only","role":"user"}`
	fxTextBlock   = `{"text":"Reading both files.","type":"text"}`
	fxUse1        = `{"id":"toolu_1","input":{"path":"a.go"},"name":"Read","type":"tool_use"}`
	fxUse2        = `{"id":"toolu_2","input":{"path":"b.go"},"name":"Read","type":"tool_use"}`
	fxAssistant1  = `{"content":[` + fxTextBlock + `,` + fxUse1 + `,` + fxUse2 + `],"role":"assistant"}`
	fxResult1     = `{"content":"package a","tool_use_id":"toolu_1","type":"tool_result"}`
	fxResult2     = `{"content":"package b","tool_use_id":"toolu_2","type":"tool_result"}`
	fxResults     = `{"content":[` + fxResult1 + `,{"cache_control":{"type":"ephemeral"},"content":"package b","tool_use_id":"toolu_2","type":"tool_result"}],"role":"user"}`
	fxSummary     = `{"text":"This session is being continued from a previous conversation. Summary: a.go and b.go were read.","type":"text"}`
	fxCompacted   = `{"content":[` + fxSummary + `,{"text":"continue","type":"text"},{"text":"continue","type":"text"},{"data":"opaque","type":"future_block"}],"role":"user"}`
)

func fxRequest(msgs ...string) string {
	return `{"max_tokens":32000,"messages":[` + strings.Join(msgs, ",") +
		`],"metadata":{"user_id":"user_abc_account_` + fxAccount + `_session_` + fxSession +
		`"},"model":"claude-test-1","seed":123456789012345678901234567890,"stream":true,"system":[` +
		fxSysA + `,` + fxSysB + `],"tools":[` + fxToolRead + `,` + fxToolEdit + `],"zzz_future":{"b":[1,2.50,true,null]}}`
}

// sse renders server-sent events, one data line per event.
func sse(events ...string) string {
	var b strings.Builder
	for _, ev := range events {
		var head struct{ Type string }
		json.Unmarshal([]byte(ev), &head)
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", head.Type, ev)
	}
	return b.String()
}

func textResponse(text string) string {
	return sse(`{"type":"message_start","message":{"id":"msg_x","type":"message","role":"assistant","content":[],"model":"claude-test-1","usage":{"input_tokens":10,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":`+fmt.Sprintf("%q", text)+`}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
		`{"type":"message_stop"}`)
}

// The first response streams the text and the two parallel tool calls that
// the second request sends back.
var fxResponse1 = sse(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"model":"claude-test-1","usage":{"input_tokens":10,"output_tokens":1}}}`,
	`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Reading "}}`,
	`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"both files."}}`,
	`{"type":"content_block_stop","index":0}`,
	`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"Read","input":{}}}`,
	`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"path\":"}}`,
	`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"a.go\"}"}}`,
	`{"type":"content_block_stop","index":1}`,
	`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_2","name":"Read","input":{}}}`,
	`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"b.go\"}"}}`,
	`{"type":"content_block_stop","index":2}`,
	`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":30}}`,
	`{"type":"message_stop"}`)

type fxCall struct{ request, response string }

// fxCalls are, in order: the first turn; the turn after two parallel tool
// calls; a turn after compaction; and the second turn again with the first
// user message edited.
var fxCalls = []fxCall{
	{fxRequest(fxUser1), fxResponse1},
	{fxRequest(fxUser1, fxAssistant1, fxResults), textResponse("Fixed both.")},
	{fxRequest(fxCompacted), textResponse("Continuing.")},
	{fxRequest(fxUser1Edited, fxAssistant1, fxResults), textResponse("Fixed a.")},
}

// writeCapture writes calls as a proxy-traffic NDJSON capture. Each entry
// carries an authorization header that must never reach the index.
func writeCapture(t *testing.T, dir string, calls []fxCall) string {
	t.Helper()
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 123e6, time.UTC)
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for i, c := range calls {
		err := enc.Encode(map[string]any{
			"timestamp":        t0.Add(time.Duration(i) * time.Second),
			"method":           "POST",
			"url":              "https://api.anthropic.com/v1/messages?beta=true",
			"domain":           "api.anthropic.com",
			"status_code":      200,
			"request_headers":  map[string][]string{"x-api-key": {fxAPIKey}},
			"response_headers": map[string][]string{"request-id": {fmt.Sprintf("req_%d", i+1)}},
			"request_body":     c.request,
			"response_body":    c.response,
			"duration_ms":      5,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "proxy-traffic.1.jsonl")
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

var fxAPIKey = "sk-ant-" + strings.Repeat("Zz9", 10)

type fixture struct {
	svc   *Service
	db    string
	path  string
	calls []trajectory.Call // in time order, with lists
}

func importFixture(t *testing.T, calls []fxCall) *fixture {
	t.Helper()
	t.Setenv("CC_INDEX_REDACT", "false")
	dir := t.TempDir()
	f := &fixture{db: filepath.Join(dir, "index.db"), path: writeCapture(t, dir, calls)}
	svc, err := New(Config{DBPath: f.db})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	f.svc = svc
	ctx := context.Background()
	n, err := svc.IndexTrajectories(ctx, f.path)
	if err != nil {
		t.Fatal(err)
	}
	if n != len(calls) {
		t.Fatalf("IndexTrajectories read %d calls, want %d", n, len(calls))
	}
	f.calls = f.load(t)
	return f
}

func (f *fixture) load(t *testing.T) []trajectory.Call {
	t.Helper()
	ctx := context.Background()
	list, err := f.svc.TrajectoryCalls(ctx, fxSession)
	if err != nil {
		t.Fatal(err)
	}
	var calls []trajectory.Call
	for _, c := range list {
		full, err := f.svc.TrajectoryCall(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		calls = append(calls, full)
	}
	return calls
}

func hashOf(t *testing.T, raw string) string {
	t.Helper()
	it, err := trajectory.NewItem(trajectory.Other, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return it.Hash
}

func hashes(refs []trajectory.Ref) []string {
	var hs []string
	for _, r := range refs {
		hs = append(hs, r.Hash)
	}
	return hs
}

func count(hs []string, h string) int {
	n := 0
	for _, x := range hs {
		if x == h {
			n++
		}
	}
	return n
}

func TestTrajectoryParallelToolResults(t *testing.T) {
	f := importFixture(t, fxCalls)
	in := hashes(f.calls[1].Input)
	for _, raw := range []string{fxResult1, fxResult2} {
		if count(in, hashOf(t, raw)) != 1 {
			t.Errorf("call 2 input has %d copies of tool_result %s, want 1", count(in, hashOf(t, raw)), raw)
		}
	}
	// What call 1 produced is what call 2 was given back.
	want := []string{hashOf(t, fxTextBlock), hashOf(t, fxUse1), hashOf(t, fxUse2)}
	if got := hashes(f.calls[0].Output); !slices.Equal(got, want) {
		t.Errorf("call 1 output = %v, want %v", got, want)
	}
	for _, h := range want {
		if count(in, h) != 1 {
			t.Errorf("call 2 input lacks call 1 output %s", h)
		}
	}
}

func TestTrajectoryLinksAPIRequests(t *testing.T) {
	f := importFixture(t, fxCalls)
	reqs, err := f.svc.QueryRequestsFiltered(context.Background(), cass.APIRequestFilter{SessionID: fxSession})
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]bool)
	for _, r := range reqs {
		ids[r.ID] = true
	}
	for i, c := range f.calls {
		if c.APIRequestID == "" || !ids[c.APIRequestID] {
			t.Errorf("call %d links to API request %q, which is not indexed", i+1, c.APIRequestID)
		}
	}
}

func TestTrajectoryCompaction(t *testing.T) {
	f := importFixture(t, fxCalls)
	before, after := hashes(f.calls[1].Input), hashes(f.calls[2].Input)
	compacted := []string{fxResult1, fxResult2, fxUse1, fxUse2, fxTextBlock}
	for _, raw := range compacted {
		h := hashOf(t, raw)
		if count(before, h) != 1 {
			t.Fatalf("call 2 should contain %s", raw)
		}
		if count(after, h) != 0 {
			t.Errorf("call 3 (after compaction) still lists %s", raw)
		}
	}
	if count(after, hashOf(t, fxSummary)) != 1 {
		t.Errorf("call 3 lacks the compaction summary")
	}
	removed, added := trajectory.Diff(f.calls[1].Input, f.calls[2].Input)
	if got := hashes(removed); len(got) != 6 { // user text, 3 assistant blocks, 2 results
		t.Errorf("diff removed %d items, want 6", len(got))
	}
	if got := hashes(added); len(got) != 4 || count(got, hashOf(t, `{"text":"continue","type":"text"}`)) != 2 {
		t.Errorf("diff added %d items, want 4 including both continue blocks", len(got))
	}
}

func TestTrajectoryEdit(t *testing.T) {
	f := importFixture(t, fxCalls)
	orig := hashOf(t, `"fix the bug in a.go and b.go"`)
	edited := hashOf(t, `"fix the bug in a.go only"`)
	if orig == edited {
		t.Fatal("edited content has the original hash")
	}
	if count(hashes(f.calls[1].Input), orig) != 1 || count(hashes(f.calls[1].Input), edited) != 0 {
		t.Errorf("call 2 no longer points to the original message")
	}
	if count(hashes(f.calls[3].Input), edited) != 1 || count(hashes(f.calls[3].Input), orig) != 0 {
		t.Errorf("call 4 does not point to the edited message")
	}
	// The old call still rebuilds to what it was sent.
	got := f.rebuild(t, f.calls[1])
	if got != fxCalls[1].request {
		t.Errorf("call 2 rebuilt after edit:\n%s\nwant\n%s", got, fxCalls[1].request)
	}
	removed, added := trajectory.Diff(f.calls[1].Input, f.calls[3].Input)
	if !slices.Equal(hashes(removed), []string{orig}) || !slices.Equal(hashes(added), []string{edited}) {
		t.Errorf("diff = -%v +%v, want only the edited message", hashes(removed), hashes(added))
	}
}

func (f *fixture) rebuild(t *testing.T, c trajectory.Call) string {
	t.Helper()
	items, err := f.svc.TrajectoryItems(context.Background(), hashes(c.Input))
	if err != nil {
		t.Fatal(err)
	}
	b, err := trajectory.Rebuild(c.Input, items)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestTrajectoryRebuildByteIdentical(t *testing.T) {
	f := importFixture(t, fxCalls)
	if len(f.calls) != len(fxCalls) {
		t.Fatalf("got %d calls, want %d", len(f.calls), len(fxCalls))
	}
	for i, c := range f.calls {
		if got := f.rebuild(t, c); got != fxCalls[i].request {
			t.Errorf("call %d rebuilt:\n%s\nwant\n%s", i+1, got, fxCalls[i].request)
		}
	}
}

// dumpTables digests every row of the trajectory tables.
func dumpTables(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h := sha256.New()
	for _, q := range []string{
		`SELECT id, hash, kind, body FROM trajectory_items ORDER BY id`,
		`SELECT * FROM trajectory_calls ORDER BY num`,
		`SELECT * FROM trajectory_refs ORDER BY call_num, side, seq`,
		`SELECT rowid FROM trajectory_items_fts ORDER BY rowid`,
		`SELECT count(*) FROM trajectory_items_fts WHERE trajectory_items_fts MATCH 'continue'`,
	} {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(h, "%q\n", vals)
		}
		rows.Close()
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func TestTrajectoryReimportIdempotent(t *testing.T) {
	f := importFixture(t, fxCalls)
	ctx := context.Background()
	st1, err := f.svc.TrajectoryStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := dumpTables(t, f.db)
	if _, err := f.svc.IndexTrajectories(ctx, f.path, filepath.Dir(f.path)); err != nil {
		t.Fatal(err)
	}
	st2, err := f.svc.TrajectoryStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st1 != st2 {
		t.Errorf("stats after re-import = %+v, want %+v", st2, st1)
	}
	if after := dumpTables(t, f.db); after != before {
		t.Errorf("re-import changed the trajectory tables")
	}
	if st1.Calls != 4 || st1.Refs == 0 {
		t.Errorf("stats = %+v, want 4 calls", st1)
	}
}

// TestTrajectoryItemsStoredOnce imports two captures whose calls share
// items, so the second import meets items an earlier transaction stored.
func TestTrajectoryItemsStoredOnce(t *testing.T) {
	f := importFixture(t, fxCalls[:2])
	ctx := context.Background()
	second := writeCapture(t, t.TempDir(), fxCalls[2:])
	if _, err := f.svc.IndexTrajectories(ctx, second); err != nil {
		t.Fatal(err)
	}
	st, err := f.svc.TrajectoryStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	distinct := map[string]bool{}
	for _, c := range fxCalls {
		_, items, err := trajectory.Split([]byte(c.request), []byte(c.response))
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			distinct[it.Hash] = true
		}
	}
	if st.Calls != 4 || st.Items != len(distinct) {
		t.Errorf("stats = %+v, want 4 calls and %d items", st, len(distinct))
	}
	// Every call shares the first system block; the index holds it once.
	items, err := f.svc.SearchTrajectoryItems(ctx, "coding agent", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Hash != hashOf(t, `{"text":"You are a coding agent.","type":"text"}`) {
		t.Errorf("search found %d items, want the one shared system block", len(items))
	}
}

func TestTrajectoryRedaction(t *testing.T) {
	secret := "AKIA" + strings.Repeat("Q7", 8)
	calls := []fxCall{{fxRequest(`{"content":[{"content":"key=` + secret + `","tool_use_id":"toolu_1","type":"tool_result"}],"role":"user"}`), textResponse("ok")}}
	dir := t.TempDir()
	path := writeCapture(t, dir, calls)
	t.Setenv("CC_INDEX_REDACT", "true")
	db := filepath.Join(dir, "index.db")
	svc, err := New(Config{DBPath: db})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.IndexTrajectories(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	svc.Close()
	raw, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	wal, _ := os.ReadFile(db + "-wal")
	for _, s := range []string{secret, fxAPIKey, "x-api-key"} {
		if bytes.Contains(raw, []byte(s)) || bytes.Contains(wal, []byte(s)) {
			t.Errorf("index contains %q", s)
		}
	}
	if !bytes.Contains(append(raw, wal...), []byte("toolu_1")) {
		t.Errorf("index lacks the tool result; the check above proves nothing")
	}
}

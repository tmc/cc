package cc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// piSession returns a representative pi JSONL session exercising the header,
// control entries (model_change, thinking_level_change), a user message, an
// assistant message with thinking/text/toolCall blocks, and a separate
// toolResult message.
const piSession = `{"type":"session","version":3,"id":"019da713-57ed-75bf-acd1-077bdb8399ad","timestamp":"2026-04-19T18:49:16.013Z","cwd":"/work/arpi"}
{"type":"model_change","id":"ac8c5212","parentId":null,"timestamp":"2026-04-19T18:49:16.092Z","provider":"anthropic","modelId":"claude-sonnet-4"}
{"type":"thinking_level_change","id":"ec7107b2","parentId":"ac8c5212","timestamp":"2026-04-19T18:49:16.092Z","thinkingLevel":"medium"}
{"type":"message","id":"ddb13842","parentId":"ec7107b2","timestamp":"2026-04-19T18:49:31.812Z","message":{"role":"user","content":[{"type":"text","text":"read main.go"}],"timestamp":1776624571810}}
{"type":"message","id":"9dba4314","parentId":"ddb13842","timestamp":"2026-04-19T18:49:42.186Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"I should read the file."},{"type":"text","text":"Reading it now."},{"type":"toolCall","id":"call_01","name":"read","arguments":{"path":"main.go"}}],"api":"anthropic-messages","provider":"anthropic","model":"claude-sonnet-4","usage":{"input":100,"output":20,"cacheRead":5,"cacheWrite":2,"totalTokens":120},"stopReason":"toolUse","timestamp":1776624571835}}
{"type":"message","id":"b2c3d4e5","parentId":"9dba4314","timestamp":"2026-04-19T18:50:01.000Z","message":{"role":"toolResult","toolCallId":"call_01","toolName":"read","content":[{"type":"text","text":"package main"}],"isError":false,"timestamp":1776624601000}}
`

func TestReadFilePi(t *testing.T) {
	root := t.TempDir()
	sessionPath := filepath.Join(root, ".pi", "agent", "sessions", "--work-arpi--", "2026-04-19T18-49-16-013Z_019da713.jsonl")
	writeTestFile(t, sessionPath, piSession)

	entries, err := ReadFile(context.Background(), sessionPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	// The selection is metadata, separate from the model that responded.
	if len(entries) != 6 || entries[1].Subtype != "model_switch" || entries[1].TurnModel != "claude-sonnet-4" ||
		entries[2].Subtype != "thinking_level_change" || entries[2].ParentUUID != entries[1].UUID {
		t.Fatalf("got %d entries, want 6: %#v", len(entries), entries)
	}
	for _, e := range entries {
		if e.Source != "pi" {
			t.Errorf("entry %q Source = %q, want pi", e.Type, e.Source)
		}
		if e.SessionID != "019da713-57ed-75bf-acd1-077bdb8399ad" {
			t.Errorf("entry %q SessionID = %q", e.Type, e.SessionID)
		}
	}

	meta := entries[0]
	if meta.Type != "session_meta" || meta.CWD != "/work/arpi" || meta.Version != "3" {
		t.Fatalf("meta = %#v", meta)
	}

	sum := Summarize(sessionPath, entries)
	if sum.SessionID != "019da713-57ed-75bf-acd1-077bdb8399ad" {
		t.Errorf("SessionID = %q", sum.SessionID)
	}
	if sum.CWD != "/work/arpi" {
		t.Errorf("CWD = %q, want /work/arpi", sum.CWD)
	}
	if sum.FirstPrompt != "read main.go" {
		t.Errorf("FirstPrompt = %q, want read main.go", sum.FirstPrompt)
	}
	if sum.Model != "claude-sonnet-4" {
		t.Errorf("Model = %q, want claude-sonnet-4", sum.Model)
	}
	// The toolResult message is a tool-result-only user message; it must not be
	// counted as a user turn.
	if sum.UserMessages != 1 || sum.AsstMessages != 1 || sum.ToolUses != 1 {
		t.Errorf("counts = user:%d asst:%d tools:%d", sum.UserMessages, sum.AsstMessages, sum.ToolUses)
	}

	assistant := entries[4]
	if assistant.Type != "assistant" {
		t.Fatalf("entries[4] = %q, want assistant", assistant.Type)
	}
	if assistant.Usage == nil || assistant.Usage.InputTokens != 100 || assistant.Usage.OutputTokens != 20 ||
		assistant.Usage.CacheReadInputTokens != 5 || assistant.Usage.CacheCreationInputTokens != 2 {
		t.Errorf("assistant usage = %#v", assistant.Usage)
	}
	// thinking is preserved as a thinking block alongside the assistant's text.
	var texts []string
	for _, b := range assistant.Message.ContentBlocks() {
		switch b.Type {
		case "thinking":
			texts = append(texts, b.Thinking)
		case "text":
			texts = append(texts, b.Text)
		}
	}
	if len(texts) != 2 || texts[0] != "I should read the file." || texts[1] != "Reading it now." {
		t.Errorf("assistant blocks = %#v, want thinking then text", texts)
	}
	uses := assistant.Message.ToolUses()
	if len(uses) != 1 || uses[0].Name != "Read" || uses[0].ID != "call_01" {
		t.Fatalf("tool uses = %#v, want one Read/call_01", uses)
	}

	toolResult := entries[5]
	if toolResult.Type != "user" {
		t.Fatalf("entries[5] = %q, want user (normalized toolResult)", toolResult.Type)
	}
	if !toolResult.Message.IsToolResultOnly() {
		t.Fatalf("toolResult entry not tool-result-only: %#v", toolResult)
	}
	results := toolResult.Message.ToolResults()
	if len(results) != 1 || results[0].ToolUseID != "call_01" || results[0].Content != "package main" || results[0].IsError {
		t.Fatalf("tool results = %#v", results)
	}
}

func TestReadFileFromPiInvalidOffset(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".pi", "agent", "sessions", "proj", "session.jsonl")
	writeTestFile(t, path, piSession)
	for _, offset := range []int64{-1, 1, int64(len(piSession) + 1)} {
		if _, _, _, err := ReadFileFrom(context.Background(), path, offset); !errors.Is(err, ErrTailInvalid) {
			t.Errorf("ReadFileFrom offset %d: got %v, want ErrTailInvalid", offset, err)
		}
	}
}

func TestReadFilePiToolErrorResult(t *testing.T) {
	root := t.TempDir()
	sessionPath := filepath.Join(root, ".pi", "agent", "sessions", "proj", "sess.jsonl")
	writeTestFile(t, sessionPath, `{"type":"session","id":"sid-err","timestamp":"2026-04-19T00:00:00.000Z","cwd":"/work/cc"}
{"type":"message","id":"a1","parentId":null,"timestamp":"2026-04-19T00:00:01.000Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"bash","arguments":{"command":"false"}}],"model":"m","timestamp":1}}
{"type":"message","id":"a2","parentId":"a1","timestamp":"2026-04-19T00:00:02.000Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"bash","content":"exit status 1","isError":true,"timestamp":2}}
`)

	entries, err := ReadFile(context.Background(), sessionPath)
	if err != nil {
		t.Fatal(err)
	}
	result := entries[len(entries)-1]
	results := result.Message.ToolResults()
	if len(results) != 1 || !results[0].IsError || results[0].Content != "exit status 1" || results[0].ToolUseID != "c1" {
		t.Fatalf("tool results = %#v, want error result for c1", results)
	}
}

func TestReadFilePiBareStringContent(t *testing.T) {
	// User messages may carry content as a bare JSON string rather than blocks.
	root := t.TempDir()
	sessionPath := filepath.Join(root, ".pi", "agent", "sessions", "proj", "s.jsonl")
	writeTestFile(t, sessionPath, `{"type":"session","id":"s","timestamp":"2026-04-19T00:00:00.000Z","cwd":"/w"}
{"type":"message","id":"u","parentId":null,"timestamp":"2026-04-19T00:00:01.000Z","message":{"role":"user","content":"plain text prompt","timestamp":1}}
`)
	entries, err := ReadFile(context.Background(), sessionPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := Summarize(sessionPath, entries).FirstPrompt; got != "plain text prompt" {
		t.Fatalf("FirstPrompt = %q, want plain text prompt", got)
	}
}

func TestReadFilePiImageBlock(t *testing.T) {
	// An assistant message may carry an image block (base64 data + mime type),
	// which maps to a canonical image ContentBlock alongside any text.
	root := t.TempDir()
	sessionPath := filepath.Join(root, ".pi", "agent", "sessions", "proj", "s.jsonl")
	writeTestFile(t, sessionPath, `{"type":"session","id":"s","timestamp":"2026-04-19T00:00:00.000Z","cwd":"/w"}
{"type":"message","id":"a","parentId":null,"timestamp":"2026-04-19T00:00:01.000Z","message":{"role":"assistant","content":[{"type":"text","text":"here is a chart"},{"type":"image","data":"aGVsbG8=","mimeType":"image/png"}],"model":"m","timestamp":1}}
`)
	entries, err := ReadFile(context.Background(), sessionPath)
	if err != nil {
		t.Fatal(err)
	}
	blocks := entries[len(entries)-1].Message.ContentBlocks()
	if len(blocks) != 2 {
		t.Fatalf("got %d blocks, want text+image: %#v", len(blocks), blocks)
	}
	if blocks[0].Type != "text" || blocks[0].Text != "here is a chart" {
		t.Fatalf("blocks[0] = %#v, want text \"here is a chart\"", blocks[0])
	}
	img := blocks[1]
	if img.Type != "image" || img.Data != "aGVsbG8=" || img.MIMEType != "image/png" {
		t.Fatalf("image block = %#v", img)
	}
}

func TestReadFilePiDropsEmptyToolResult(t *testing.T) {
	root := t.TempDir()
	sessionPath := filepath.Join(root, ".pi", "agent", "sessions", "proj", "s.jsonl")
	// A toolResult with no id, no content, and no error carries nothing and
	// must not produce an entry; an erroring one with empty content must.
	writeTestFile(t, sessionPath, `{"type":"session","id":"s","timestamp":"2026-04-19T00:00:00.000Z","cwd":"/w"}
{"type":"message","id":"e1","parentId":null,"timestamp":"2026-04-19T00:00:01.000Z","message":{"role":"toolResult","content":"","timestamp":1}}
{"type":"message","id":"e2","parentId":"e1","timestamp":"2026-04-19T00:00:02.000Z","message":{"role":"toolResult","toolCallId":"c2","content":"","isError":true,"timestamp":2}}
`)
	entries, err := ReadFile(context.Background(), sessionPath)
	if err != nil {
		t.Fatal(err)
	}
	// session_meta + the erroring tool result only.
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2 (empty tool result dropped): %#v", len(entries), entries)
	}
	results := entries[1].Message.ToolResults()
	if len(results) != 1 || !results[0].IsError || results[0].ToolUseID != "c2" {
		t.Fatalf("kept result = %#v, want erroring c2", results)
	}
}

func TestReadFilePiBareStringThinking(t *testing.T) {
	// Two paths that the block-array tests miss: an assistant message whose
	// content is a bare string (not a block array), and a toolResult whose
	// content is a block array carrying a thinking block (exercising
	// piContentText's array+thinking branch rather than piBlocks).
	root := t.TempDir()
	sessionPath := filepath.Join(root, ".pi", "agent", "sessions", "proj", "s.jsonl")
	writeTestFile(t, sessionPath, `{"type":"session","id":"s","timestamp":"2026-04-19T00:00:00.000Z","cwd":"/w"}
{"type":"message","id":"a","parentId":null,"timestamp":"2026-04-19T00:00:01.000Z","message":{"role":"assistant","content":"bare assistant reply","model":"m","timestamp":1}}
{"type":"message","id":"b","parentId":"a","timestamp":"2026-04-19T00:00:02.000Z","message":{"role":"toolResult","toolCallId":"c1","content":[{"type":"thinking","thinking":"pondering"},{"type":"text","text":"the answer"}],"timestamp":2}}
`)
	entries, err := ReadFile(context.Background(), sessionPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := entries[1].Message.TextContent(); got != "bare assistant reply" {
		t.Errorf("assistant bare-string text = %q, want %q", got, "bare assistant reply")
	}
	results := entries[2].Message.ToolResults()
	if len(results) != 1 || results[0].Content != "pondering\nthe answer" {
		t.Fatalf("tool result content = %#v, want thinking+text joined", results)
	}
}

func TestFindSessionFilesPi(t *testing.T) {
	root := t.TempDir()
	piHome := filepath.Join(root, "pi")
	sessionPath := filepath.Join(piHome, "sessions", "--work-find--", "ts_id.jsonl")
	writeTestFile(t, sessionPath, `{"type":"session","id":"sid","timestamp":"2030-01-01T00:00:00.000Z","cwd":"/work/find"}
{"type":"message","id":"u","parentId":null,"timestamp":"2030-01-01T00:00:01.000Z","message":{"role":"user","content":[{"type":"text","text":"hi"}],"timestamp":1}}
`)
	if err := os.Chtimes(sessionPath, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CLAUDE_HOME", filepath.Join(root, "claude"))
	t.Setenv("GEMINI_HOME", filepath.Join(root, "gemini"))
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))
	t.Setenv("OPENCODE_HOME", filepath.Join(root, "opencode"))
	t.Setenv("PI_CODING_AGENT_DIR", piHome)
	t.Setenv("ANTIGRAVITY_HOMES", "")
	t.Setenv("ANTIGRAVITY_HOME", filepath.Join(root, "antigravity-empty"))
	if err := os.MkdirAll(filepath.Join(root, "claude", "projects"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Match by cwd recorded in the session header (the encoded dir is lossy).
	got, err := FindSessionFiles(context.Background(), 24*time.Hour, "find")
	if err != nil {
		t.Fatalf("FindSessionFiles: %v", err)
	}
	if len(got) != 1 || got[0] != sessionPath {
		t.Fatalf("FindSessionFiles = %v, want [%s]", got, sessionPath)
	}
}

func TestReadFileFromPi(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "agent", "sessions", "proj", "session.jsonl")
	writeTestFile(t, path, `{"type":"session","id":"sid","timestamp":"2026-01-01T00:00:00Z","cwd":"/work"}`+"\n"+
		`{"type":"message","id":"u","timestamp":"2026-01-01T00:00:01Z","message":{"role":"user","content":"first"}}`+"\n")
	entries, off, _, err := ReadFileWithOffset(context.Background(), path)
	if err != nil || len(entries) != 2 {
		t.Fatalf("initial = %d, %v", len(entries), err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(`{"type":"message","id":"a","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","content":"second"}}` + "\n")
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	tail, next, _, err := ReadFileFrom(context.Background(), path, off)
	if err != nil || len(tail) != 1 || tail[0].Message.TextContent() != "second" || next <= off {
		t.Fatalf("tail = %#v, %d, %v", tail, next, err)
	}
}

func TestPiIndexEntries(t *testing.T) {
	root := t.TempDir()
	piHome := filepath.Join(root, "pi")
	sessionPath := filepath.Join(piHome, "sessions", "--work-idx--", "ts_id.jsonl")
	writeTestFile(t, sessionPath, `{"type":"session","id":"idx-sid","timestamp":"2030-01-01T00:00:00.000Z","cwd":"/work/idx"}
{"type":"message","id":"u","parentId":null,"timestamp":"2030-01-01T00:00:01.000Z","message":{"role":"user","content":[{"type":"text","text":"first prompt here"}],"timestamp":1}}
`)
	if err := os.Chtimes(sessionPath, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_HOME", filepath.Join(root, "claude"))
	t.Setenv("GEMINI_HOME", filepath.Join(root, "gemini"))
	t.Setenv("OPENCODE_HOME", filepath.Join(root, "opencode"))
	t.Setenv("PI_CODING_AGENT_DIR", piHome)
	t.Setenv("ANTIGRAVITY_HOMES", "")
	t.Setenv("ANTIGRAVITY_HOME", filepath.Join(root, "antigravity-empty"))
	if err := os.MkdirAll(filepath.Join(root, "claude", "projects"), 0o755); err != nil {
		t.Fatal(err)
	}

	all, err := AllIndexEntries(24*time.Hour, "idx")
	if err != nil {
		t.Fatalf("AllIndexEntries: %v", err)
	}
	var found *IndexEntry
	for i := range all {
		if all[i].FullPath == sessionPath {
			found = &all[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("pi session not in index: %#v", all)
	}
	if found.SessionID != "idx-sid" || found.ProjectPath != "/work/idx" || found.FirstPrompt != "first prompt here" {
		t.Fatalf("index entry = %#v", *found)
	}
}

func TestPiSwitchAndNestedResults(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".pi", "agent", "sessions", "work", "test.jsonl")
	writeTestFile(t, path, `{"type":"session","version":3,"id":"s","cwd":"/src"}
{"type":"model_change","id":"a","modelId":"first"}
{"type":"message","id":"b","parentId":"a","message":{"role":"assistant","content":[{"type":"tool_use","name":"edit","id":"tool","input":{"path":"a.go","oldText":"a","newText":"b"}}]}}
{"type":"message","id":"c","parentId":"b","message":{"role":"user","content":[{"type":"tool_result","toolCallId":"tool","isError":true,"content":[{"type":"text","text":"conflict"}]}]}}
{"type":"compaction","id":"d","parentId":"c","summary":"retry","tokensBefore":92}
{"type":"model_change","id":"e","parentId":"d","modelId":"second"}
{"type":"message","id":"f","parentId":"e","message":{"role":"assistant","content":[],"stopReason":"stop","usage":{"input":5,"output":2}}}`)
	es, err := ReadFile(t.Context(), path)
	if err != nil || len(es) != 7 {
		t.Fatalf("read %d entries: %v", len(es), err)
	}
	if es[1].Subtype != "model_switch" || es[2].Message.Model != "first" || es[2].ParentUUID != "a" {
		t.Errorf("first response = %+v", es[2])
	}
	uses, results := es[2].Message.ToolUses(), es[3].Message.ToolResults()
	if len(uses) != 1 || uses[0].InputPath() != "a.go" || len(uses[0].TextEdits()) != 1 ||
		len(results) != 1 || results[0].ToolUseID != "tool" || !results[0].IsError || results[0].Content != "conflict" || len(results[0].ContentRaw) == 0 {
		t.Fatalf("pair = %+v, %+v", uses, results)
	}
	if es[4].Subtype != "compact_boundary" || es[4].CompactMetadata.PreTokens != 92 || es[5].TurnModel != "second" ||
		es[6].Message.Model != "second" || es[6].Message.Usage.OutputTokens != 2 {
		t.Errorf("last entries = %+v", es[4:])
	}
}

// Pi --mode json repeats final messages in turn_end and agent_end.
// Partial updates, tool execution events and the repeated copies must
// not produce additional transcript messages.
func TestPiJSONEvents(t *testing.T) {
	const input = `{"type":"session","version":3,"id":"live","timestamp":"2026-01-01T00:00:00Z","cwd":"/work"}
{"type":"agent_start"}
{"type":"message_end","message":{"role":"system","content":"","sections":{"intro":null},"toolsAdded":[],"timestamp":1767225600100}}
{"type":"message_end","message":{"role":"user","content":"hello","timestamp":1767225600200}}
{"type":"message_start","message":{"role":"assistant","model":"alias","content":[],"stopReason":"pending"}}
{"type":"message_update","usage":{"input":26},"assistantMessageEvent":{"type":"text_delta","delta":"x"}}
{"type":"message_end","message":{"role":"assistant","model":"alias","responseModel":"concrete","responseId":"response-1","durationMs":109,"content":[{"type":"toolCall","id":"call","name":"read","arguments":{"path":"go.mod"},"namespace":"ns"}],"usage":{"input":10,"output":2},"timestamp":1767225600300}}
{"type":"tool_execution_end","toolCallId":"call","result":{"content":"ok"},"isError":false}
{"type":"message_end","message":{"role":"toolResult","toolCallId":"call","toolName":"read","content":[{"type":"text","text":"ok"},{"type":"image","data":"eA==","mimeType":"image/png"}],"nestedCalls":{"complete":true,"calls":[{"name":"hidden","id":"other","status":"ok"}]},"timestamp":1767225600400}}
{"type":"turn_end","message":{"role":"assistant","model":"alias","content":"copy","usage":{"input":10,"output":2}}}
{"type":"compaction_end","result":{"summary":"checkpoint","tokensBefore":79,"usage":{"input":3,"output":2}}}
{"type":"entry_appended","entry":{"type":"usage","id":"m","kind":"warm","model":"extra","usage":{"cacheRead":22}}}
{"type":"agent_end","messages":[{"role":"assistant","content":"copy"}]}
{"type":"agent_settled"}`
	es, err := ReadAll(t.Context(), strings.NewReader(input))
	if err != nil || len(es) != 14 {
		t.Fatalf("read %d entries: %v", len(es), err)
	}
	if es[0].Version != "3" || es[0].SessionID != "live" || es[0].Source != "pi" || !es[2].IsMeta || !bytes.Contains(es[2].Data, []byte("sections")) {
		t.Fatalf("metadata = %+v", es[:3])
	}
	if sum := Summarize("", es); sum.UserMessages != 1 || sum.AsstMessages != 1 || sum.ToolUses != 1 || sum.Model != "concrete" || sum.Compactions != 1 {
		t.Fatalf("summary = %+v", sum)
	}
	if e := es[6]; e.RequestedModel != "alias" || e.RequestID != "response-1" || e.DurationMs != 109 || e.Timestamp.UnixMilli() != 1767225600300 || !bytes.Contains(e.Data, []byte("namespace")) {
		t.Errorf("response = %+v", e)
	}
	r := es[8].Message.ToolResults()
	if len(r) != 1 || r[0].Content != "ok" || r[0].Name != "Read" || r[0].ToolUseID != "call" || !bytes.Contains(r[0].ContentRaw, []byte("image/png")) || !bytes.Contains(es[8].Data, []byte("nestedCalls")) {
		t.Errorf("result = %+v", r)
	}
	if e := es[10]; e.Summary != "checkpoint" || e.CompactMetadata.PreTokens != 79 || e.Usage.OutputTokens != 2 {
		t.Errorf("compaction = %+v", e)
	}
	if e := es[11]; e.Operation != "warm" || e.TurnModel != "extra" || e.Usage.CacheReadInputTokens != 22 {
		t.Errorf("entry_appended = %+v", e)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, e := range es {
		if err := enc.Encode(e); err != nil {
			t.Fatal(err)
		}
	}
	again, err := ReadAll(t.Context(), &buf)
	if err != nil || len(again) != len(es) {
		t.Fatalf("reread %d entries: %v", len(again), err)
	}
	original := strings.Split(input, "\n")
	for i, e := range again {
		if string(e.Data) != original[i] {
			t.Errorf("native event %d changed: %s", i, e.Data)
		}
		want, _ := json.Marshal(es[i])
		got, _ := json.Marshal(e)
		if !bytes.Equal(got, want) {
			t.Errorf("entry %d changed: %s -> %s", i, want, got)
		}
	}
}

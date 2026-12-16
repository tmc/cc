package codexread

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDecodeNormalizedSessionMeta(t *testing.T) {
	line := []byte(`{"type":"session_meta","sessionId":"ag-session","source":"antigravity","subtype":"session_meta"}`)
	if _, isCodex, _ := Decode(line); isCodex {
		t.Fatal("Decode classified normalized session metadata as a Codex envelope")
	}
}

func TestDecodeCodexSessionMeta(t *testing.T) {
	line := []byte(`{"timestamp":"2026-07-22T00:00:00Z","type":"session_meta","payload":{"id":"codex-session","cwd":"/tmp/project"}}`)
	entry, isCodex, ok := Decode(line)
	if !isCodex || !ok {
		t.Fatalf("Decode = (_, %v, %v), want (_, true, true)", isCodex, ok)
	}
	if entry.SessionID != "codex-session" || entry.CWD != "/tmp/project" {
		t.Fatalf("entry = %+v", entry)
	}
}

func TestNativeToolOutcome(t *testing.T) {
	for _, tt := range []struct {
		name, output, status, exit string
		legacyError                bool
	}{
		{"stderr at zero exit", `{"output":"all good","stderr":"error budget available","metadata":{"exit_code":0}}`, "success", "0", true},
		{"ordinary text", `"possible errors and panic handlers"`, "success", "", true},
		{"nested status", `{"output":"answer","metadata":{"exit_code":2}}`, "error", "2", true},
		{"top level status", `{"output":"answer","exit_code":3}`, "error", "3", false},
		{"explicit error", `{"error":"unavailable"}`, "error", "", true},
		{"code in header", `"Chunk ID: a\nWall time: 0.1 seconds\nProcess exited with code 7\nOutput:\nanswer"`, "error", "7", false},
		{"code in body", `"Wall time: 0.1 seconds\nProcess exited with code 0\nOutput:\nProcess exited with code 5"`, "success", "0", false},
		{"legacy exec", `"Exit code: 8\nWall time: 0.1 seconds\nOutput:\nanswer"`, "error", "8", false},
		{"apply patch", `"apply_patch verification failed: fixture"`, "error", "", true},
		{"script error", `[{"type":"input_text","text":"Script failed\nWall time 0.1 seconds\nOutput:\n"},{"type":"input_text","text":"details"}]`, "error", "", true},
		{"script payload", `[{"type":"input_text","text":"Script completed\nWall time 0.1 seconds\nOutput:\n"},{"type":"input_text","text":"Script failed"}]`, "success", "", true},
		{"image first", `[{"type":"input_image","text":"Script failed"}]`, "success", "", true},
		{"array wrapper", `[{"type":"input_text","text":"{\"exit_code\":4,\"output\":\"example\"}"}]`, "error", "4", false},
		{"user rejection", `"exec command rejected by user"`, "denied", "", false},
		{"short abort", `"aborted by user after 0.4s"`, "interrupted", "", false},
		{"exec abort", `"Wall time: 0.2 seconds\naborted by user"`, "interrupted", "", false},
		{"other abort", `"aborted operation in example"`, "success", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			line := []byte(`{"type":"response_item","payload":{"type":"function_call_output","call_id":"call","output":` + tt.output + `}}`)
			e, _, ok := Decode(line)
			if !ok {
				t.Fatal("missing result")
			}
			blocks := e.Message.ToolResults()
			if len(blocks) != 1 || blocks[0].Status != tt.status || blocks[0].IsError != tt.legacyError {
				t.Fatalf("result = %+v, want status %q and is_error %t", blocks, tt.status, tt.legacyError)
			}
			exit := ""
			if task := e.ToolUseResult.Task; task != nil && task.ExitCode != nil {
				exit = strconv.Itoa(*task.ExitCode)
			}
			if exit != tt.exit {
				t.Errorf("exit code = %q, want %q", exit, tt.exit)
			}
		})
	}
}

func TestTurnAborted(t *testing.T) {
	for _, tt := range []struct {
		payload string
		want    bool
	}{
		{`{"type":"turn_aborted","reason":"interrupted","turn_id":"turn"}`, true},
		{`{"type":"turn_aborted","reason":"review_ended"}`, false},
		{`{"type":"turn_aborted","reason":"interrupted","error":{"message":"unavailable"}}`, false},
	} {
		e, _, ok := DecodePayload("event_msg", time.Time{}, json.RawMessage(tt.payload))
		if ok != tt.want || ok && (e.Subtype != "turn_aborted" || e.Source != "codex" || e.Type != "system" || e.UUID != "turn") {
			t.Errorf("DecodePayload(%s) = %+v, %v", tt.payload, e, ok)
		}
	}
}

func TestMessageUUID(t *testing.T) {
	e, _, ok := Decode([]byte(`{"type":"response_item","payload":{"type":"message","id":"prompt","role":"user","content":[{"type":"input_text","text":"Try again"}]}}`))
	if !ok || e.UUID != "prompt" {
		t.Fatalf("prompt UUID = %q", e.UUID)
	}
}

func ExampleReadHeader() {
	input := strings.NewReader(`{"type":"session_meta","payload":{"id":"child","parent_thread_id":"lead"}}
{"type":"session_meta","payload":{"id":"lead"}}`)
	e, err := ReadHeader(input)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(e.SessionID, e.ParentThreadID)
	// Output:
	// child lead
}

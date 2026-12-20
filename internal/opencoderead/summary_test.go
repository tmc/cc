package opencoderead

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadTreeSummaryMatchesFullRead(t *testing.T) {
	root := t.TempDir()
	storage := filepath.Join(root, "storage")
	sessionPath := filepath.Join(storage, "session", "proj", "ses_sum1.json")
	writeTreeFile(t, sessionPath, `{"id":"ses_sum1","directory":"/work/a","title":"Refactor index","time":{"created":1700000000000,"updated":1700000010000}}`)

	// Message 1: user preamble (should be skipped for FirstPrompt, still counted).
	writeTreeFile(t, filepath.Join(storage, "message", "ses_sum1", "msg_01.json"), `{"id":"msg_01","sessionID":"ses_sum1","role":"user","time":{"created":1700000001000}}`)
	writeTreeFile(t, filepath.Join(storage, "part", "msg_01", "prt_01.json"), `{"id":"prt_01","sessionID":"ses_sum1","messageID":"msg_01","type":"text","text":"<instructions>system preamble</instructions>"}`)

	// Message 2: real user prompt.
	writeTreeFile(t, filepath.Join(storage, "message", "ses_sum1", "msg_02.json"), `{"id":"msg_02","sessionID":"ses_sum1","role":"user","path":{"cwd":"/work/b"},"time":{"created":1700000002000}}`)
	writeTreeFile(t, filepath.Join(storage, "part", "msg_02", "prt_02.json"), `{"id":"prt_02","sessionID":"ses_sum1","messageID":"msg_02","type":"text","text":"fix slow indexing"}`)

	// Message 3: assistant with large tool output.
	writeTreeFile(t, filepath.Join(storage, "message", "ses_sum1", "msg_03.json"), `{"id":"msg_03","sessionID":"ses_sum1","role":"assistant","time":{"created":1700000003000}}`)
	bigOutput := strings.Repeat("x", 16*1024)
	partJSON, _ := json.Marshal(map[string]any{
		"id": "prt_03", "sessionID": "ses_sum1", "messageID": "msg_03",
		"type": "tool", "tool": "bash",
		"state": map[string]any{"status": "completed", "output": bigOutput},
	})
	writeTreeFile(t, filepath.Join(storage, "part", "msg_03", "prt_03.json"), string(partJSON))

	// Message 4: second user message.
	writeTreeFile(t, filepath.Join(storage, "message", "ses_sum1", "msg_04.json"), `{"id":"msg_04","sessionID":"ses_sum1","role":"user","time":{"created":1700000004000}}`)
	writeTreeFile(t, filepath.Join(storage, "part", "msg_04", "prt_04.json"), `{"id":"prt_04","sessionID":"ses_sum1","messageID":"msg_04","type":"text","text":"looks good"}`)

	// Message 5: compact summary (excluded from message counts, carries final CWD).
	writeTreeFile(t, filepath.Join(storage, "message", "ses_sum1", "msg_05.json"), `{"id":"msg_05","sessionID":"ses_sum1","role":"assistant","path":{"cwd":"/work/b"},"summary":true,"time":{"created":1700000005000}}`)

	sum, ok, err := ReadTreeSummary(context.Background(), sessionPath)
	if err != nil {
		t.Fatalf("ReadTreeSummary: %v", err)
	}
	if !ok {
		t.Fatal("ReadTreeSummary ok = false, want true")
	}
	if sum.SessionID != "ses_sum1" {
		t.Errorf("SessionID = %q, want ses_sum1", sum.SessionID)
	}
	if sum.CustomTitle != "Refactor index" {
		t.Errorf("CustomTitle = %q, want Refactor index", sum.CustomTitle)
	}
	if sum.CWD != "/work/b" {
		t.Errorf("CWD = %q, want /work/b", sum.CWD)
	}
	if sum.FirstPrompt != "fix slow indexing" {
		t.Errorf("FirstPrompt = %q, want %q", sum.FirstPrompt, "fix slow indexing")
	}
	if sum.UserMessages != 3 || sum.AsstMessages != 1 {
		t.Errorf("counts = user:%d asst:%d, want user:3 asst:1", sum.UserMessages, sum.AsstMessages)
	}
	if !sum.FirstTime.Equal(unixMillis(1700000000000)) || !sum.LastTime.Equal(unixMillis(1700000005000)) {
		t.Errorf("times = %v..%v, want %v..%v", sum.FirstTime, sum.LastTime, unixMillis(1700000000000), unixMillis(1700000005000))
	}
	if dir := MessageDir(sessionPath); dir != filepath.Join(storage, "message", "ses_sum1") {
		t.Errorf("MessageDir = %q, want %q", dir, filepath.Join(storage, "message", "ses_sum1"))
	}
}

func TestDiscoverActiveSincePartFallback(t *testing.T) {
	root := t.TempDir()
	storage := filepath.Join(root, "storage")
	sessionPath := filepath.Join(storage, "session", "proj", "ses_old.json")
	writeTreeFile(t, sessionPath, `{"id":"ses_old","directory":"/work/old","time":{"created":1700000000000,"updated":1700000000000}}`)
	msgPath := filepath.Join(storage, "message", "ses_old", "msg_a.json")
	writeTreeFile(t, msgPath, `{"id":"msg_a","sessionID":"ses_old","role":"user","time":{"created":1700000001000}}`)
	partPath := filepath.Join(storage, "part", "msg_a", "prt_a.json")
	writeTreeFile(t, partPath, `{"id":"prt_a","sessionID":"ses_old","messageID":"msg_a","type":"text","text":"fresh part"}`)

	oldTime := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(sessionPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(msgPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	// partPath stays fresh (now), so Discover(since=24h) must include ses_old.
	sessions, err := Discover(context.Background(), root, time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(sessions) != 1 || sessions[0].ID != "ses_old" {
		t.Fatalf("Discover = %+v, want [ses_old]", sessions)
	}
}

func BenchmarkReadTreeSummaryVsReadFile(b *testing.B) {
	root := b.TempDir()
	storage := filepath.Join(root, "storage")
	sessionPath := filepath.Join(storage, "session", "proj", "ses_bench.json")
	writeBenchFile(b, sessionPath, `{"id":"ses_bench","directory":"/work/bench","title":"Bench","time":{"created":1700000000000,"updated":1700000099000}}`)

	bigPayload := strings.Repeat("tool output line\n", 1024)
	for i := range 20 {
		id := fmt.Sprintf("msg_%02d", i)
		role := "assistant"
		if i%5 == 0 {
			role = "user"
		}
		writeBenchFile(b, filepath.Join(storage, "message", "ses_bench", id+".json"),
			fmt.Sprintf(`{"id":%q,"sessionID":"ses_bench","role":%q,"time":{"created":%d}}`, id, role, 1700000000000+i*1000))
		if role == "user" {
			writeBenchFile(b, filepath.Join(storage, "part", id, "prt_0.json"),
				fmt.Sprintf(`{"id":"prt_0","sessionID":"ses_bench","messageID":%q,"type":"text","text":"prompt %d"}`, id, i))
		} else {
			for p := range 5 {
				partJSON, _ := json.Marshal(map[string]any{
					"id": fmt.Sprintf("prt_%d", p), "sessionID": "ses_bench", "messageID": id,
					"type": "tool", "tool": "bash",
					"state": map[string]any{"status": "completed", "output": bigPayload},
				})
				writeBenchFile(b, filepath.Join(storage, "part", id, fmt.Sprintf("prt_%d.json", p)), string(partJSON))
			}
		}
	}

	ctx := context.Background()
	b.Run("ReadTreeSummary", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, ok, err := ReadTreeSummary(ctx, sessionPath); err != nil || !ok {
				b.Fatalf("ReadTreeSummary: %v, ok=%v", err, ok)
			}
		}
	})
	b.Run("ReadFile", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := ReadFile(ctx, sessionPath); err != nil {
				b.Fatalf("ReadFile: %v", err)
			}
		}
	})
}

func writeTreeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeBenchFile(b *testing.B, path, content string) {
	b.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		b.Fatal(err)
	}
}

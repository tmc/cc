package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccusage"
)

// TestToGeminiMessagesDrops asserts that tool_use, tool_result, and
// subagent entries are counted in dropCounts and reported to stderr,
// and that assistant token usage round-trips into geminiChatMessage.Tokens.
func TestToGeminiMessagesDrops(t *testing.T) {
	ts := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
	entries := []cc.Entry{
		{
			UUID:      "u1",
			Timestamp: ts,
			Message: &cc.Message{
				Role:    "user",
				Content: json.RawMessage(`"hello"`),
			},
		},
		{
			UUID:      "u2",
			Timestamp: ts,
			Message: &cc.Message{
				Role:    "assistant",
				Model:   "claude-opus-4-7",
				Content: json.RawMessage(`[{"type":"text","text":"reply"},{"type":"tool_use","name":"Bash","id":"t1"}]`),
				Usage: &cc.Usage{
					InputTokens:          100,
					OutputTokens:         50,
					CacheReadInputTokens: 25,
				},
			},
		},
		{
			UUID:      "u3",
			Timestamp: ts,
			Message: &cc.Message{
				Role:    "user",
				Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]`),
			},
		},
		{
			UUID:        "u4",
			Timestamp:   ts,
			IsSidechain: true,
			Message: &cc.Message{
				Role:    "assistant",
				Content: json.RawMessage(`"subagent output"`),
			},
		},
	}

	msgs, drops := toGeminiMessages(entries)

	if drops.toolUses != 1 {
		t.Errorf("toolUses = %d, want 1", drops.toolUses)
	}
	if drops.toolResults != 1 {
		t.Errorf("toolResults = %d, want 1", drops.toolResults)
	}
	if drops.subagents != 1 {
		t.Errorf("subagents = %d, want 1", drops.subagents)
	}

	var asst *geminiChatMessage
	for i := range msgs {
		if msgs[i].Type == "gemini" {
			asst = &msgs[i]
			break
		}
	}
	if asst == nil {
		t.Fatal("no assistant message emitted")
	}
	if len(msgs) != 2 || asst.Content != "reply" {
		t.Fatalf("unexpected transfer of tool data: %+v", msgs)
	}
	if asst.Tokens.Input != 125 || asst.Tokens.Total != 175 || asst.Tokens.Output != 50 || asst.Tokens.Cached != 25 {
		t.Errorf("tokens = %+v, want {125 50 25 175}", asst.Tokens)
	}

	var buf bytes.Buffer
	drops.warn(&buf)
	out := buf.String()
	for _, want := range []string{"1 tool_use", "1 tool_result", "1 subagent"} {
		if !strings.Contains(out, want) {
			t.Errorf("warn output missing %q; got:\n%s", want, out)
		}
	}
}

func TestEncodeChat(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "projects.json"), []byte(`{"projects":{"/work/example":"demo"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 16, 10, 7, 0, 0, time.UTC)
	entries := []cc.Entry{
		{UUID: "q", Timestamp: start, Message: &cc.Message{Role: "user", Content: json.RawMessage(`"question"`)}},
		{UUID: "a", Timestamp: start.Add(time.Second), Message: &cc.Message{Role: "assistant", Content: json.RawMessage(`"answer"`), Model: "alpha", Usage: &cc.Usage{InputTokens: 8, OutputTokens: 5, CacheReadInputTokens: 3, CacheCreationInputTokens: 2}}},
	}
	msgs, _ := toGeminiMessages(entries)
	chat := geminiChatFile{SessionID: "abcd-1234", ProjectHash: fmt.Sprintf("%x", sha256.Sum256([]byte("/work/example"))), StartTime: formatTS(start), LastUpdated: formatTS(entries[1].Timestamp), Messages: msgs}
	path, err := defaultGeminiOutPath("/work/example", chat.SessionID, chat.StartTime)
	if err != nil || path != filepath.Join(home, "tmp", "demo", "chats", "session-2026-12-16T10-07-abcd1234.jsonl") {
		t.Fatalf("default path %s, %v", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		path    string
		journal bool
	}{{path, true}, {strings.TrimSuffix(path, "l"), false}, {filepath.Join(home, "copy.json"), false}} {
		t.Run(filepath.Base(tt.path), func(t *testing.T) {
			data, err := encodeChat(chat, tt.journal)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(tt.path, data, 0600); err != nil {
				t.Fatal(err)
			}
			got, err := cc.ReadFile(t.Context(), tt.path)
			if err != nil || len(got) != 3 {
				t.Fatalf("decoded %d entries: %v", len(got), err)
			}
			if got[0].CWD != "/work/example" || got[1].Message.TextContent() != "question" || got[2].Message.TextContent() != "answer" || got[2].Message.Model != "alpha" {
				t.Errorf("chat content differs: %+v", got)
			}
			u := ccusage.FromEntries("gemini", got)
			if len(u) != 1 || u[0].Input != 10 || u[0].CacheRead != 3 || u[0].Output != 5 || u[0].Total() != 18 {
				t.Errorf("usage = %+v", u)
			}
			fromPipe, err := cc.ReadAll(t.Context(), bytes.NewReader(data))
			if err != nil || len(fromPipe) != 3 || fromPipe[2].Message.TextContent() != "answer" {
				t.Fatalf("read pipe: %d entries, %v", len(fromPipe), err)
			}
		})
	}
}

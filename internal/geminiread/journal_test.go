package geminiread

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func ExampleIsHeader() {
	fmt.Println(IsHeader([]byte(`{"sessionId":"s","projectHash":"p"}`)))
	// Output: true
}

func ExampleReadJournal() {
	sc := bufio.NewScanner(strings.NewReader(`{"sessionId":"s","projectHash":"p"}
{"id":"user","type":"user","content":"draft"}
{"$patch":{"id":"user","content":"final"}}`))
	sc.Scan()
	entries, err := ReadJournal(context.Background(), "", sc)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(entries[1].Message.TextContent())
	// Output: final
}

func ExampleSuperseded() {
	fmt.Println(Superseded("session-s.jsonl"))
	// Output: false
}

func TestJournal(t *testing.T) {
	for _, tt := range []struct {
		name, change, want string
	}{
		{"replace", `{"id":"a","type":"gemini","content":"new"}`, "new b"},
		{"remove", `{"$patch":{"removeIds":["bad","a"]}}`, "b"},
		{"missing", `{"$patch":{"id":"missing","content":"new"}}`, "a b"},
		{"suffix", `{"$patch":{"orderIds":["a","a","missing"]}}`, "b a"},
		{"rewind", `{"$rewindTo":"b"}`, "a"},
		{"reset", `{"$rewindTo":"missing"}`, ""},
		{"set", `{"$set":{"messages":[{"id":"c","type":"gemini","content":"c"}]}}`, "c"},
		{"empty", `{"$set":{"messages":[]}}`, ""},
		{"metadata", `{"$set":{"summary":"topic"}}`, "a b"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sc := bufio.NewScanner(strings.NewReader(`{"sessionId":"s","projectHash":"p"}
{"id":"a","type":"gemini","content":"a"}
{"id":"b","type":"gemini","content":"b"}
` + tt.change))
			sc.Scan()
			got, err := ReadJournal(t.Context(), "", sc)
			if err != nil {
				t.Fatal(err)
			}
			var parts []string
			for _, e := range got[1:] {
				parts = append(parts, e.Message.TextContent())
			}
			if text := strings.Join(parts, " "); text != tt.want {
				t.Errorf("got %q, want %q", text, tt.want)
			}
		})
	}
}

func TestMigrated(t *testing.T) {
	file := filepath.Join(t.TempDir(), "session-2026-12-16T01-02-test.json")
	if !IsSessionPath(file+"l") || Superseded(file) {
		t.Fatal("journal or migration check failed")
	}
	if err := os.WriteFile(file+"l", []byte(`{"sessionId":"s","projectHash":"h"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if !Superseded(file) {
		t.Fatal("expected migrated snapshot")
	}
}

func ExampleReadSnapshot() {
	data := []byte(`{"sessionId":"example","messages":[{"id":"u","type":"user","content":"hello"}]}`)
	entries, err := ReadSnapshot(context.Background(), "", data)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(entries[0].SessionID, entries[1].Message.TextContent())
	// Output:
	// example hello
}

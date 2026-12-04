package cccapture

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func spoolEvent() Event {
	return Event{
		Agent:      "claude-code",
		Event:      "Stop",
		SessionID:  "synthetic-session",
		Transcript: "/synthetic/transcript.jsonl",
		CWD:        "/synthetic/repo",
	}
}

func TestSpoolSchema(t *testing.T) {
	for _, agent := range []string{"claude-code", "codex"} {
		t.Run(agent, func(t *testing.T) {
			spool := Spool{Dir: filepath.Join(t.TempDir(), "spool")}
			ev := spoolEvent()
			ev.Agent = agent
			ev.Timestamp = time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
			for i := 0; i < 2; i++ {
				if err := spool.Append(ev); err != nil {
					t.Fatal(err)
				}
			}
			info, err := os.Stat(spool.Dir)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != 0700 {
				t.Fatalf("spool mode %o, want 700", got)
			}
			entries, err := os.ReadDir(spool.Dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 2 {
				t.Fatalf("got %d records, want 2", len(entries))
			}
			for _, ent := range entries {
				if filepath.Ext(ent.Name()) != ".jsonl" {
					t.Fatalf("unexpected spool entry %q", ent.Name())
				}
				info, err := ent.Info()
				if err != nil {
					t.Fatal(err)
				}
				if got := info.Mode().Perm(); got != 0600 {
					t.Fatalf("record mode %o, want 600", got)
				}
				line, err := os.ReadFile(filepath.Join(spool.Dir, ent.Name()))
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Count(line, []byte{'\n'}) != 1 || line[len(line)-1] != '\n' {
					t.Fatalf("record is not one complete line")
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(line, &fields); err != nil {
					t.Fatal(err)
				}
				var keys []string
				for k := range fields {
					keys = append(keys, k)
				}
				slices.Sort(keys)
				want := []string{"agent", "cwd", "event", "session_id", "timestamp", "transcript_path"}
				if !slices.Equal(keys, want) {
					t.Fatalf("record fields %v, want %v", keys, want)
				}
				var got Event
				if err := json.Unmarshal(line, &got); err != nil {
					t.Fatal(err)
				}
				if got != ev {
					t.Fatalf("record %+v, want %+v", got, ev)
				}
			}
		})
	}
}

func TestSpoolInvalidEvent(t *testing.T) {
	for _, tt := range []struct {
		name string
		edit func(*Event)
	}{
		{"agent", func(e *Event) { e.Agent = "other" }},
		{"empty event", func(e *Event) { e.Event = "" }},
		{"free text event", func(e *Event) { e.Event = "a prompt" }},
		{"empty session", func(e *Event) { e.SessionID = "" }},
		{"large session", func(e *Event) { e.SessionID = strings.Repeat("s", 257) }},
		{"control in session", func(e *Event) { e.SessionID = "id\nbody" }},
		{"relative cwd", func(e *Event) { e.CWD = "dir" }},
		{"missing transcript", func(e *Event) { e.Transcript = "" }},
		{"control in path", func(e *Event) { e.Transcript = "/path/with\ntext" }},
		{"invalid UTF-8", func(e *Event) { e.CWD = "/path/\xff" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ev := spoolEvent()
			tt.edit(&ev)
			spool := Spool{Dir: filepath.Join(t.TempDir(), "spool")}
			if err := spool.Append(ev); err == nil {
				t.Fatal("Append succeeded")
			}
			if _, err := os.Stat(spool.Dir); !os.IsNotExist(err) {
				t.Fatalf("stat invalid event spool: %v", err)
			}
		})
	}
}

func TestSpoolDirectory(t *testing.T) {
	for _, kind := range []string{"symlink", "shared", "file"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			spool := Spool{Dir: filepath.Join(root, "spool")}
			var err error
			switch kind {
			case "symlink":
				err = os.Symlink(root, spool.Dir)
			case "shared":
				err = os.Mkdir(spool.Dir, 0700)
				if err == nil {
					err = os.Chmod(spool.Dir, 0755)
				}
			case "file":
				err = os.WriteFile(spool.Dir, nil, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := spool.Append(spoolEvent()); err == nil {
				t.Fatal("Append succeeded")
			}
		})
	}
}

func BenchmarkSpoolAppend(b *testing.B) {
	spool := Spool{Dir: filepath.Join(b.TempDir(), "spool")}
	ev := spoolEvent()
	for b.Loop() {
		if err := spool.Append(ev); err != nil {
			b.Fatal(err)
		}
	}
}

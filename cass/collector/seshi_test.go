package collector_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/collector"
)

const (
	seshiFixtureID  = "0599c7c1da38bbbd5996504b729a21a3ee981b546ef97d31f3ebc99d7a050bbf"
	seshiFixtureDir = "owners/mira/sessions/" + seshiFixtureID
	seshiBaseHash   = "63a22d968c302e952b71175bb8899cc9d240673ffbe42990243d00ceffb62352"
	seshiHeadHash   = "d594477c3deaa95970ec9bbdeced4d32833472f62005a2ffde060c1a32ef025b"
)

func ExampleSeshi_Name() {
	var c collector.Seshi
	fmt.Println(c.Name())
	// Output: seshi
}

func ExampleSeshi_Detect() {
	c := &collector.Seshi{Root: "testdata/seshi"}
	result, err := c.Detect(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Agent, result.Found)
	// Output: seshi true
}

func ExampleSeshi_Scan() {
	root, err := os.MkdirTemp("", "seshi-example-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(root)
	if err := expandSeshiFixture(root); err != nil {
		log.Fatal(err)
	}

	c := &collector.Seshi{Root: root}
	out := make(chan cass.Session)
	done := make(chan error, 1)
	go func() { done <- c.Scan(context.Background(), cass.ScanConfig{}, out) }()
	for session := range out {
		fmt.Println(session.Title)
		for _, msg := range session.Messages {
			if msg.Role == "assistant" {
				fmt.Println(msg.Content)
			}
		}
	}
	if err := <-done; err != nil {
		log.Fatal(err)
	}
	// Output:
	// Find the heliotrope sample
	// The crocus label is ready.
}

func materializeSeshiStore(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := expandSeshiFixture(root); err != nil {
		t.Fatal(err)
	}
	return root
}

// The fixture keeps its trace objects as plain JSON for review. A seshi file
// store has the same tree with each trace gzip-compressed.
func expandSeshiFixture(root string) error {
	if err := os.CopyFS(root, os.DirFS("testdata/seshi")); err != nil {
		return err
	}
	for _, hash := range []string{seshiBaseHash, seshiHeadHash} {
		path := filepath.Join(root, seshiFixtureDir, "trace."+hash+".json")
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := writeSeshiTrace(path+".gz", data); err != nil {
			return err
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return nil
}

func readSeshiFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeSeshiTrace(path string, data []byte) error {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(data); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func scanSeshi(t *testing.T, root string, cfg cass.ScanConfig) []cass.Session {
	t.Helper()
	c := &collector.Seshi{Root: root}
	out := make(chan cass.Session)
	done := make(chan error, 1)
	go func() { done <- c.Scan(t.Context(), cfg, out) }()
	var got []cass.Session
	for s := range out {
		got = append(got, s)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return got
}

func TestSeshiDetect(t *testing.T) {
	root := materializeSeshiStore(t)
	link := filepath.Join(t.TempDir(), "mirror")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	unrelated := t.TempDir()
	if err := os.MkdirAll(filepath.Join(unrelated, "owners", "mira"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		path string
		want bool
	}{
		{"store", root, true},
		{"symlink to store", link, true},
		{"unrelated owners", unrelated, false},
		{"local file URL", (&url.URL{Scheme: "file", Path: root}).String(), true},
		{"empty directory", t.TempDir(), false},
		{"missing directory", filepath.Join(root, "missing"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &collector.Seshi{Root: tt.path}
			got, err := c.Detect(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if c.Name() != "seshi" || got.Agent != "seshi" || got.Found != tt.want {
				t.Errorf("Detect = %+v, Name = %q, want Found=%t for seshi", got, c.Name(), tt.want)
			}
			if tt.want && !slices.Equal(got.Paths, []string{root}) {
				t.Errorf("Detect paths = %v, want [%s]", got.Paths, root)
			}
		})
	}
}

func TestSeshiRemoteURL(t *testing.T) {
	for _, loc := range []string{"s3://garden/archive", "file://other-host/archive"} {
		c := &collector.Seshi{Root: loc}
		got, err := c.Detect(t.Context())
		if err == nil || got.Found {
			t.Errorf("Detect(%q) = %+v, %v, want invalid local store", loc, got, err)
		}
	}
}

func TestSeshiMarker(t *testing.T) {
	root := materializeSeshiStore(t)
	path := filepath.Join(root, "seshi.json")
	marker := string(readSeshiFile(t, path))
	for _, tt := range []struct {
		name, old, replacement string
		want                   bool
	}{
		{"layout version two", "seshi/layout/1", "seshi/layout/2", true},
		{"unknown layout", "seshi/layout/1", "seshi/layout/9", false},
		{"unknown trace format", "seshi/trace/1", "seshi/trace/9", false},
		{"broken marker JSON", "{", "!", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(strings.ReplaceAll(marker, tt.old, tt.replacement)), 0o644); err != nil {
				t.Fatal(err)
			}
			c := &collector.Seshi{Root: root}
			got, err := c.Detect(t.Context())
			if (err == nil) != tt.want || got.Found != tt.want {
				t.Errorf("Detect = %+v, %v, want valid store=%t", got, err, tt.want)
			}
		})
	}
}

func TestSeshiScan(t *testing.T) {
	root := materializeSeshiStore(t)
	got := scanSeshi(t, root, cass.ScanConfig{})
	if len(got) != 1 {
		t.Fatalf("Scan returned %d sessions, want 1", len(got))
	}
	s := got[0]
	for _, tt := range []struct{ field, got, want string }{
		{"ID", s.ID, seshiFixtureID},
		{"Agent", s.Agent, "seshi"},
		{"Workspace", s.Workspace, "/work/indigo"},
		{"Branch", s.Branch, "labels"},
		{"Title", s.Title, "Find the heliotrope sample"},
		{"SourcePath", s.SourcePath, filepath.Join(root, seshiFixtureDir, "metadata.json")},
		{"StartedAt", s.StartedAt.UTC().Format(time.RFC3339), "2026-11-30T12:00:01Z"},
		{"EndedAt", s.EndedAt.UTC().Format(time.RFC3339), "2026-11-30T12:00:12Z"},
	} {
		t.Run(tt.field, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("%s = %q, want %q", tt.field, tt.got, tt.want)
			}
		})
	}
	for key, want := range map[string]string{
		"owner": "mira", "session_id": "garden-notes", "source": "codex", "format": "codex", "model": "sample-model",
	} {
		if got := s.Metadata[key]; got != want {
			t.Errorf("Metadata[%q] = %v, want %q", key, got, want)
		}
	}
	want := []struct{ role, text, at string }{
		{"user", "Find the heliotrope sample", "12:00:01"},
		{"tool_call", `Lookup {"label":"blue"}`, "12:00:02"},
		{"tool_result", "Drawer seven", "12:00:03"},
		{"assistant", "The crocus label is ready.", "12:00:12"},
	}
	if len(s.Messages) != len(want) {
		t.Fatalf("Scan returned %d messages, want %d", len(s.Messages), len(want))
	}
	for i, w := range want {
		m := s.Messages[i]
		if m.Role != w.role || m.Content != w.text || m.CreatedAt.UTC().Format("15:04:05") != w.at {
			t.Errorf("Messages[%d] = %+v, want %v", i, m, w)
		}
	}
	if s.Stats.Turns != 1 || s.Stats.ToolCalls != 1 || s.Stats.ToolBreakdown["Lookup"] != 1 || s.Stats.DurationSecs != 11 {
		t.Errorf("unexpected stats %+v", s.Stats)
	}
}

func TestSeshiNativeID(t *testing.T) {
	for _, tt := range []struct {
		name, nativeID, want string
	}{
		{"session ID", "", "garden-notes"},
		{"source agent ID", "original-garden", "original-garden"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := materializeSeshiStore(t)
			if tt.nativeID != "" {
				file := filepath.Join(root, seshiFixtureDir, "metadata.json")
				var p map[string]json.RawMessage
				if err := json.Unmarshal(readSeshiFile(t, file), &p); err != nil {
					t.Fatal(err)
				}
				p["native_session_id"], _ = json.Marshal(tt.nativeID)
				b, err := json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got := scanSeshi(t, root, cass.ScanConfig{})
			if len(got) != 1 {
				t.Fatalf("got %d sessions, want 1", len(got))
			}
			if got[0].NativeID != tt.want || got[0].ID != seshiFixtureID {
				t.Errorf("got native %q, archive %q; want %q, %q", got[0].NativeID, got[0].ID, tt.want, seshiFixtureID)
			}
		})
	}
}

func TestSeshiScanFiles(t *testing.T) {
	const base = "trace." + seshiBaseHash + ".json"
	const head = "trace." + seshiHeadHash + ".json"
	const pointer = "metadata.json"
	healthy := materializeSeshiStore(t)
	for _, tt := range []struct {
		name, file, old, replacement string
		wantSession                  bool
	}{
		{"broken pointer JSON", pointer, `"schema"`, "{", false},
		{"unknown pointer schema", pointer, "seshi/metadata/1", "seshi/metadata/9", false},
		{"headless stub", pointer, `"head": "` + seshiHeadHash + `",`, "", false},
		{"wrong archive", pointer, seshiFixtureID, strings.Repeat("f", 64), false},
		{"invalid trace key", pointer, seshiHeadHash, "../other", false},
		{"missing head object", head, "", "", false},
		{"broken gzip", head, "", "uncompressed text", false},
		{"damaged gzip trailer", base, "", "checksum", false},
		{"broken trace JSON", head, `"schema"`, "{", false},
		{"unknown trace schema", head, "seshi/trace/1", "seshi/trace/9", false},
		{"unknown event role", base, `"role": "tool_result"`, `"role": "unknown"`, false},
		{"duplicate event index", base, `"index": 1`, `"index": 0`, false},
		{"gap in event indexes", head, `"index": 0`, `"index": 2`, false},
		{"trace hash mismatch", base, seshiBaseHash, seshiHeadHash, false},
		{"trace format mismatch", head, `"format": "codex"`, `"format": "cursor"`, false},
		{"superseded base", pointer, `"traces": [`, `"traces": [{"content_hash":"` + strings.Repeat("f", 64) + `","records":2,"created_at":"2026-11-01T00:00:00Z"},`, true},
		{"old pointer format", pointer, `"format"`, `"agent"`, true},
		{"old trace format", head, `"format"`, `"agent"`, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := materializeSeshiStore(t)
			path := filepath.Join(root, seshiFixtureDir, tt.file)
			src := filepath.Join("testdata/seshi", seshiFixtureDir, tt.file)
			if tt.file != pointer {
				path += ".gz"
			}
			var err error
			switch {
			case tt.old != "":
				data := string(readSeshiFile(t, src))
				if !strings.Contains(data, tt.old) {
					t.Fatalf("fixture %s missing %q", src, tt.old)
				}
				data = strings.ReplaceAll(data, tt.old, tt.replacement)
				if tt.file == pointer {
					err = os.WriteFile(path, []byte(data), 0o644)
				} else {
					err = writeSeshiTrace(path, []byte(data))
				}
			case tt.replacement == "":
				err = os.Remove(path)
			case tt.replacement == "checksum":
				data := readSeshiFile(t, path)
				data[len(data)-8] ^= 1 // CRC32 in the gzip trailer.
				err = os.WriteFile(path, data, 0o644)
			default:
				err = os.WriteFile(path, []byte(tt.replacement), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
			// A broken session should not produce a partial conversation or
			// prevent the scanner from reaching the healthy store.
			got := scanSeshi(t, root, cass.ScanConfig{Paths: []string{root, healthy}})
			var paths []string
			for _, s := range got {
				paths = append(paths, s.SourcePath)
			}
			want := []string{filepath.Join(healthy, seshiFixtureDir, pointer)}
			if tt.wantSession {
				want = append([]string{filepath.Join(root, seshiFixtureDir, pointer)}, want...)
			}
			if !slices.Equal(paths, want) {
				t.Errorf("Scan emitted %v, want %v", paths, want)
			}
		})
	}
}

func TestSeshiScanConfig(t *testing.T) {
	root := materializeSeshiStore(t)
	for _, tt := range []struct {
		name string
		cfg  cass.ScanConfig
		want int
	}{
		{"project matches", cass.ScanConfig{Project: "indigo"}, 1},
		{"project absent", cass.ScanConfig{Project: "sundial"}, 0},
		{"since after last change", cass.ScanConfig{Since: time.Now().Add(24 * time.Hour)}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := scanSeshi(t, root, tt.cfg); len(got) != tt.want {
				t.Errorf("Scan emitted %d sessions, want %d", len(got), tt.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	out := make(chan cass.Session)
	c := &collector.Seshi{Root: root}
	if err := c.Scan(ctx, cass.ScanConfig{}, out); !errors.Is(err, context.Canceled) {
		t.Errorf("Scan after cancellation = %v, want context.Canceled", err)
	}
	if _, ok := <-out; ok {
		t.Error("Scan left its channel open after cancellation")
	}
}

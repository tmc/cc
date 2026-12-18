package collector

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
)

func TestCollectorModelHistory(t *testing.T) {
	for _, tc := range []struct {
		name    string
		session func(t *testing.T) cass.Session
	}{
		{"openclaw", func(t *testing.T) cass.Session {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			const log = `{"type":"session","id":"chat"}
{"type":"message","message":{"role":"user","content":"hello"}}
{"type":"model_change","modelId":"a"}
{"type":"message","message":{"role":"assistant","content":"first"}}
{"type":"message","message":{"role":"assistant","model":"b","content":[{"type":"text","text":"second"}]}}
{"type":"model_change","modelId":"a"}
{"type":"message","message":{"role":"assistant","content":"third"}}
{"type":"model_change","modelId":"unused"}`
			if err := os.WriteFile(path, []byte(log), 0600); err != nil {
				t.Fatal(err)
			}
			s, err := new(OpenClaw).parseSession(path, "agent")
			if err != nil {
				t.Fatal(err)
			}
			if s.Metadata["selected_model"] != "unused" {
				t.Errorf("selected model = %v", s.Metadata["selected_model"])
			}
			return s
		}},
		{"cursor", func(t *testing.T) cass.Session {
			const log = `{"messages":[{"role":"user","text":"hello","model":"unused"},{"role":"assistant","model":"a","text":"first"},{"message":{"role":"assistant","text":"second","modelId":"b"}},{"role":"assistant","modelName":"a","text":"third"}]}`
			s, err := cursorSessionsFromValue("db", "work", time.Time{}, "table", "key", []byte(log))
			if err != nil {
				t.Fatal(err)
			}
			if len(s) != 1 {
				t.Fatalf("got %d sessions", len(s))
			}
			return s[0]
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.session(t)
			history, _ := s.Metadata["model_history"].([]string)
			if !slices.Equal(history, []string{"a", "b", "a"}) || s.Metadata["model"] != "a" {
				t.Fatalf("model history = %v, latest = %v", history, s.Metadata["model"])
			}
			b, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			var got cass.Session
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}
			var models []string
			for _, m := range got.Messages {
				models = append(models, m.Model)
			}
			if !slices.Equal(models, []string{"", "a", "b", "a"}) {
				t.Errorf("models = %v", models)
			}
		})
	}
}

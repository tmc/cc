package ccstore_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/ccstore"
)

func ExampleFromClaudeCode() {
	entries := []cc.Entry{
		{Type: "user", Message: &cc.Message{Role: "user", Content: json.RawMessage(`"Hello"`)}},
		{Type: "assistant", Message: &cc.Message{Role: "assistant", Content: json.RawMessage(`"Hi"`)}},
	}
	trace, err := ccstore.FromClaudeCode(entries)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, e := range trace.Events {
		fmt.Println(e.Role, e.Text)
	}
	// Output:
	// user Hello
	// assistant Hi
}

const parentPrompt = `{"type":"user","sessionId":"parent","message":{"role":"user","content":"inspect"}}`
const parentReply = `{"type":"assistant","sessionId":"parent","isApiErrorMessage":true,"message":{"role":"assistant","model":"<synthetic>","content":"overloaded"}}`
const childPrompt = `{"type":"user","sessionId":"parent","isSidechain":true,"agentId":"child","teamName":"demo","agentName":"tester","message":{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"RklYVFVSRQ=="}}]}}`
const childReply = `{"type":"assistant","sessionId":"parent","isSidechain":true,"agentId":"child","message":{"role":"assistant","content":"image received"}}`

func TestFromClaudeCodeSession(t *testing.T) {
	for _, tt := range []struct {
		name, id     string
		lines, texts []string
		extra        string
		parent       string
	}{
		{"parent", "parent", []string{parentPrompt, childPrompt, childReply, parentReply}, []string{"inspect", "overloaded"},
			`{"schema":"cc/1","stats":{"embedded_sidechain_entries":2,"api_errors":1}}`, ""},
		{"standalone agent", "agent-child", []string{childPrompt, childReply}, []string{"[image]", "image received"},
			`{"schema":"cc/1","team_name":"demo","agent_name":"tester","agent_id":"child"}`, "parent"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			entries, err := cc.ReadAll(t.Context(), strings.NewReader(strings.Join(tt.lines, "\n")))
			if err != nil {
				t.Fatal(err)
			}
			original, err := json.Marshal(entries)
			if err != nil {
				t.Fatal(err)
			}
			var first []byte
			for i := 0; i < 3; i++ {
				trace, err := ccstore.FromClaudeCode(entries)
				if err != nil {
					t.Fatal(err)
				}
				wire, err := json.Marshal(trace)
				if err != nil {
					t.Fatal(err)
				}
				if err := ccstore.Check(wire); err != nil {
					t.Fatal(err)
				}
				if i == 0 {
					first = wire
				} else if !bytes.Equal(wire, first) {
					t.Fatal("trace changed between runs")
				}
				if trace.SessionID == nil || *trace.SessionID != tt.id {
					t.Errorf("session_id = %v, want %s", trace.SessionID, tt.id)
				}
				if len(trace.LLMCalls) != 0 {
					t.Errorf("unexpected calls: %+v", trace.LLMCalls)
				}
				var texts []string
				for _, e := range trace.Events {
					texts = append(texts, e.Text)
				}
				if !slices.Equal(texts, tt.texts) {
					t.Errorf("texts = %q, want %q", texts, tt.texts)
				}
				if bytes.Contains(wire, []byte("RklYVFVSRQ==")) {
					t.Error("trace contains image payload")
				}
				meta := map[string]json.RawMessage{"cc": json.RawMessage(tt.extra), "normalizer": json.RawMessage(`{"name":"github.com/tmc/cc","version":"1"}`)}
				if tt.parent != "" {
					meta["parent_session_id"], _ = json.Marshal(tt.parent)
				}
				compareClaudeJSON(t, "metadata", trace.Metadata, meta)
			}
			if after, err := json.Marshal(entries); err != nil || !bytes.Equal(after, original) {
				t.Fatal("normalization changed the input")
			}
		})
	}
}

func TestFromClaudeCodeReject(t *testing.T) {
	for _, tt := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"empty", nil, "no user"},
		{"user only", []string{parentPrompt}, "no assistant"},
		{"assistant only", []string{parentReply}, "no user"},
		{"mixed sessions", []string{parentPrompt, strings.Replace(parentReply, `"parent"`, `"other"`, 1)}, "multiple session IDs"},
		{"mixed agents", []string{childPrompt, strings.Replace(childReply, `"child"`, `"other"`, 1)}, "multiple agent IDs"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			entries, err := cc.ReadAll(t.Context(), strings.NewReader(strings.Join(tt.lines, "\n")))
			if err != nil {
				t.Fatal(err)
			}
			trace, err := ccstore.FromClaudeCode(entries)
			if err == nil || !strings.Contains(err.Error(), tt.want) || !reflect.DeepEqual(trace, ccstore.Trace{}) {
				t.Fatalf("got trace %v, error %v; want empty trace and %q", trace, err, tt.want)
			}
		})
	}
}

func TestFromClaudeCodeRequiredField(t *testing.T) {
	entries, err := cc.ReadAll(t.Context(), strings.NewReader(parentPrompt+"\n"+parentReply))
	if err != nil {
		t.Fatal(err)
	}
	trace, err := ccstore.FromClaudeCode(entries)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(trace)
	if err != nil {
		t.Fatal(err)
	}
	if err := ccstore.Check(data); err != nil {
		t.Fatalf("valid trace: %v", err)
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatal(err)
	}
	delete(obj, "events")
	data, err = json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := ccstore.Check(data); err == nil || !strings.Contains(err.Error(), `missing "events"`) {
		t.Errorf("Check after deleting events = %v", err)
	}
}

func TestFromClaudeCodeRedactedEntries(t *testing.T) {
	const home = "/home/example"
	key := "sk-" + strings.Repeat("a", 32)
	// Put the key across the cutoff. A size measured or an excerpt taken
	// before redaction would describe a different result.
	output := strings.Repeat("x", 1220) + key + strings.Repeat("y ", 700) + home
	rawOutput, err := json.Marshal(output)
	if err != nil {
		t.Fatal(err)
	}
	rows := []string{
		`{"type":"user","cwd":"/home/example/work","message":{"role":"user","content":"` + key + `"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"r","name":"Read","input":{"file_path":"/home/example/note"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"r","content":` + string(rawOutput) + `}]}}`,
	}
	entries, err := cc.ReadAll(t.Context(), strings.NewReader(strings.Join(rows, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	redact := ccredact.Transcript{Redactor: ccredact.Redactor{Home: home}}
	for i, e := range entries {
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		safe, _ := redact.JSON(raw)
		var entry cc.Entry
		if err := json.Unmarshal(safe, &entry); err != nil {
			t.Fatal(err)
		}
		entries[i] = entry
	}
	trace, err := ccstore.FromClaudeCode(entries)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(trace)
	if err != nil {
		t.Fatal(err)
	}
	if err := ccstore.Check(wire); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(wire, []byte("sk-")) || bytes.Contains(wire, []byte(home)) || !bytes.Contains(wire, []byte("[REDACTED_API_KEY]")) || !bytes.Contains(wire, []byte("~/note")) {
		t.Fatal("redacted trace did not preserve the expected substitutions")
	}
	safeText, _ := redact.Redactor.String(output)
	size := trace.Events[len(trace.Events)-1].Size
	if size == nil || size.Chars != len(safeText) {
		t.Errorf("size = %+v, want %d redacted ASCII characters", size, len(safeText))
	}
}

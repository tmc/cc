package otelitem

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tmc/cc/internal/ccmodel"
)

// The expected hashes below are independent SHA-256 test vectors over the
// canonical bytes documented on item. The messages differ only in role.
func TestItemRoleHash(t *testing.T) {
	var s Store
	hashes, err := s.Intern([]json.RawMessage{
		json.RawMessage(`{"content":"x","role":"user"}`),
		json.RawMessage(`{"role":"assistant","content":"x"}`),
		json.RawMessage(`{ "role": "user", "content": "\u0078" }`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if hashes[0] == hashes[1] {
		t.Fatal("different roles have the same message hash")
	}
	want := []string{
		"533ab7f800367193a90d50eb425bccfbf6b777661b3a11775a96e210def89813",
		"086e1c0a777678a7655c185fbaabde2c23ba80df4511b01ebc6e8539c1d28749",
		"533ab7f800367193a90d50eb425bccfbf6b777661b3a11775a96e210def89813",
	}
	if !slices.Equal(hashes, want) {
		t.Errorf("hashes = %v, want %v", hashes, want)
	}
	if len(s.records) != 2 {
		t.Errorf("got %d records, want 2", len(s.records))
	}
}

func TestItemRebuild(t *testing.T) {
	call := `{"type":"tool_use","name":"f","input":{"n":9007199254740993},"id":"t"}`
	result := `{"type":"tool_result","tool_use_id":"t","content":[{"nested":"one stored result"}]}`
	messages := []json.RawMessage{
		json.RawMessage(`{"role":"assistant","content":[{"type":"text","text":"⛅"},` + call + `]}`),
		json.RawMessage(`{"role":"user","content":[` + result + `]}`),
		json.RawMessage(`{"role":"user","name":"editor","content":[null,{"item":"literal"},` + result + `],"extra":{"n":8.0E+999},"optional":null}`),
		json.RawMessage(`{"role":"user","content":"unicode \ud83d\ude00 and an escape \\udc00"}`),
	}
	messages = append(messages, messages[0])
	var s Store
	hashes, err := s.Intern(messages)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.records) != 6 { // Four messages, one tool call and one result.
		t.Fatalf("got %d records, want 6", len(s.records))
	}
	hash, err := s.InternBlock("assistant", json.RawMessage(call))
	if err != nil || len(s.records) != 6 || hash != "a5cadae9c822a015483b6e58789b15a9d779d77289f381f403c79ada2b34a36a" {
		t.Fatalf("re-interned call = %q, %v, records %d", hash, err, len(s.records))
	}
	var out bytes.Buffer
	if err := s.Write(&out); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out.String(), "one stored result"); got != 1 {
		t.Errorf("got %d copies of tool result, want 1", got)
	}
	dict, err := Read(&out)
	if err != nil {
		t.Fatal(err)
	}
	got, err := dict.Rebuild(hashes)
	if err != nil || len(got) != len(messages) {
		t.Fatalf("rebuilt %d messages: %v", len(got), err)
	}
	decode := func(raw json.RawMessage) any {
		t.Helper()
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for i, msg := range messages {
		if !reflect.DeepEqual(decode(msg), decode(got[i])) {
			t.Errorf("message %d = %s, want %s", i, got[i], msg)
		}
	}
}

func TestReadItemsIntegrity(t *testing.T) {
	var s Store
	_, err := s.Intern([]json.RawMessage{json.RawMessage(`{"role":"user","content":[{"type":"tool_result","content":"sample"}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := s.Write(&out); err != nil {
		t.Fatal(err)
	}
	_, withoutChild, _ := strings.Cut(out.String(), "\n")
	for _, tt := range []struct{ name, stream string }{
		{"corrupt", strings.Replace(out.String(), "sample", "changed", 1)},
		{"dangling", withoutChild},
		{"duplicate", out.String() + out.String()},
		{"missing role", `{"hash":"x","type":"message","content":"sample"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Read(strings.NewReader(tt.stream)); err == nil {
				t.Error("Read accepted invalid dictionary")
			}
		})
	}
}

func TestItemRejectsAmbiguousJSON(t *testing.T) {
	for _, raw := range []string{
		`{"role":"user","content":{"dupe":null,"d\u0075pe":12}}`,
		`{"role":"user","content":"\uD800 "}`,
		`{"role":"user","content":"\uDC00"}`,
		`{"role":"user","content":"\uD800\u0041"}`,
		`{"role":"user","content":"` + "\xff" + `"}`,
		`{"role":"user"} {}`,
	} {
		var s Store
		if _, err := s.Intern([]json.RawMessage{json.RawMessage(raw)}); err == nil {
			t.Errorf("accepted invalid or ambiguous message %q", raw)
		}
	}
}

func TestEntry(t *testing.T) {
	for _, e := range []ccmodel.Entry{
		{Type: "progress", Data: json.RawMessage(`{"z":1e2,"a":"hello <world>"}`)},
		{Type: "attachment", Attachment: &ccmodel.Attachment{Type: "goal_status", Condition: "done"}},
		{Type: "attachment", Attachment: &ccmodel.Attachment{Type: "future", Raw: json.RawMessage(`{"z":42,"b":true,"type":"future"}`)}},
	} {
		var s Store
		hash, err := s.InternEntry(e)
		if err != nil {
			t.Fatal(err)
		}
		var stream bytes.Buffer
		if err := s.Write(&stream); err != nil {
			t.Fatal(err)
		}
		s2, err := Read(&stream)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s2.Entry(hash)
		if err != nil {
			t.Fatal(err)
		}
		wantJSON, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		gotJSON, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(gotJSON, wantJSON) {
			t.Errorf("Entry(%s) = %s, want %s", hash, gotJSON, wantJSON)
		}
	}
}

func TestEntryIntegrity(t *testing.T) {
	var s Store
	if _, err := s.InternEntry(ccmodel.Entry{Data: json.RawMessage{'"', 0xff, '"'}}); err == nil {
		t.Error("accepted invalid UTF-8 in raw entry field")
	}
	eh, err := s.InternEntry(ccmodel.Entry{Type: "progress"})
	if err != nil {
		t.Fatal(err)
	}
	mh, err := s.Intern([]json.RawMessage{json.RawMessage(`{"role":"user","content":"synthetic"}`)})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{mh[0], "absent"} {
		if _, err := s.Entry(h); err == nil {
			t.Errorf("Entry(%q) accepted missing or non-entry item", h)
		}
	}
	var stream bytes.Buffer
	if err := s.Write(&stream); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(strings.NewReader(strings.Replace(stream.String(), "progress", "system", 1))); err == nil {
		t.Error("accepted changed entry content")
	}
	for _, tt := range []struct {
		role, typ string
		content   any
	}{
		{"user", "entry", `{"type":"system"}`},
		{"cc", "entry", 42},
		{"cc", "entry", "null"},
		{"cc", "entry", "{"},
		{"cc", "message", map[string]any{"content": []any{map[string]any{"item": eh}}}},
	} {
		it, err := newItem(tt.role, tt.typ, tt.content)
		if err != nil {
			t.Fatal(err)
		}
		record, err := json.Marshal(it)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Read(io.MultiReader(bytes.NewReader(stream.Bytes()), bytes.NewReader(record))); err == nil {
			t.Errorf("accepted invalid item %s", record)
		}
	}
}

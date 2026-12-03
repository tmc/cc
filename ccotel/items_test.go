package ccotel

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The expected hashes below are independent SHA-256 test vectors over the
// canonical bytes documented on item. The messages differ only in role.
func TestItemRoleHash(t *testing.T) {
	var s itemStore
	hashes, err := s.intern([]json.RawMessage{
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
	var s itemStore
	hashes, err := s.intern(messages)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.records) != 6 { // Four messages, one tool call and one result.
		t.Fatalf("got %d records, want 6", len(s.records))
	}
	hash, err := s.internBlock("assistant", json.RawMessage(call))
	if err != nil || len(s.records) != 6 || hash != "a5cadae9c822a015483b6e58789b15a9d779d77289f381f403c79ada2b34a36a" {
		t.Fatalf("re-interned call = %q, %v, records %d", hash, err, len(s.records))
	}
	var out bytes.Buffer
	if err := s.write(&out); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out.String(), "one stored result"); got != 1 {
		t.Errorf("got %d copies of tool result, want 1", got)
	}
	dict, err := readItems(&out)
	if err != nil {
		t.Fatal(err)
	}
	got, err := dict.rebuild(hashes)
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
	var s itemStore
	_, err := s.intern([]json.RawMessage{json.RawMessage(`{"role":"user","content":[{"type":"tool_result","content":"sample"}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := s.write(&out); err != nil {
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
			if _, err := readItems(strings.NewReader(tt.stream)); err == nil {
				t.Error("readItems accepted invalid dictionary")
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
		var s itemStore
		if _, err := s.intern([]json.RawMessage{json.RawMessage(raw)}); err == nil {
			t.Errorf("accepted invalid or ambiguous message %q", raw)
		}
	}
}

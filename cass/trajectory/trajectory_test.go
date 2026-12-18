package trajectory

import (
	"slices"
	"strings"
	"testing"
)

func TestCanonical(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"sorted keys", `{"b": 1, "a": [1.50, "x<y"]}`, `{"a":[1.50,"x<y"],"b":1}`},
		{"escapes", `"é\/"`, `"é/"`},
		{"big integer", `123456789012345678901234567890`, `123456789012345678901234567890`},
		{"exponent kept", `[1e3, -0.0]`, `[1e3,-0.0]`},
		{"duplicate key", `{"a":1,"a":2}`, `{"a":2}`},
		{"nested", `{"z":{"y":null,"x":true}}`, `{"z":{"x":true,"y":null}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Canonical([]byte(tt.in))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("Canonical(%s) = %s, want %s", tt.in, got, tt.want)
			}
		})
	}
	for _, bad := range []string{``, `{"a":1} {}`, `{"a":`} {
		if _, err := Canonical([]byte(bad)); err == nil {
			t.Errorf("Canonical(%q) succeeded", bad)
		}
	}
}

func itemMap(items []Item) map[string][]byte {
	m := make(map[string][]byte)
	for _, it := range items {
		m[it.Hash] = it.Body
	}
	return m
}

func paths(refs []Ref) []string {
	var p []string
	for _, r := range refs {
		p = append(p, string(r.Kind)+" "+r.Path)
	}
	return p
}

func TestSplitRebuild(t *testing.T) {
	tests := []struct {
		name  string
		in    string
		want  string // canonical form, written by hand
		paths []string
	}{
		{
			name:  "string system and content",
			in:    `{ "system": "be brief", "model": "m", "messages": [ {"role": "user", "content": "hi"} ] }`,
			want:  `{"messages":[{"content":"hi","role":"user"}],"model":"m","system":"be brief"}`,
			paths: []string{"other ", "system system", "message messages/0/content"},
		},
		{
			name: "odd messages kept whole",
			in:   `{"messages":[{"role":"user","content":[]},{"role":"user","content":"x","id":7},42,{"role":"assistant","content":[{"type":"text","text":"a"},{"type":"server_tool_use","id":"s"},{"type":"web_search_tool_result"},{"type":"new"}]}],"tools":null}`,
			want: `{"messages":[{"content":[],"role":"user"},{"content":"x","id":7,"role":"user"},42,{"content":[{"text":"a","type":"text"},{"id":"s","type":"server_tool_use"},{"type":"web_search_tool_result"},{"type":"new"}],"role":"assistant"}],"tools":null}`,
			paths: []string{"other ", "message messages/0", "message messages/1", "other messages/2",
				"message messages/3/content/0", "tool_use messages/3/content/1", "tool_result messages/3/content/2", "other messages/3/content/3"},
		},
		{
			name:  "empty arrays",
			in:    `{"system":[],"tools":[],"messages":[]}`,
			want:  `{"messages":[],"system":[],"tools":[]}`,
			paths: []string{"other "},
		},
		{
			name:  "not an object",
			in:    `[1, 2]`,
			want:  `[1,2]`,
			paths: []string{"other "},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, items, err := Split([]byte(tt.in), nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := paths(c.Input); !slices.Equal(got, tt.paths) {
				t.Errorf("refs = %q, want %q", got, tt.paths)
			}
			got, err := Rebuild(c.Input, itemMap(items))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("Rebuild = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestSplitCacheControlMoves(t *testing.T) {
	a := `{"messages":[{"role":"user","content":[{"type":"text","text":"one","cache_control":{"type":"ephemeral"}},{"type":"text","text":"two"}]}]}`
	b := `{"messages":[{"role":"user","content":[{"type":"text","text":"one"},{"type":"text","text":"two","cache_control":{"type":"ephemeral"}}]}]}`
	ca, ia, err := Split([]byte(a), nil)
	if err != nil {
		t.Fatal(err)
	}
	cb, ib, err := Split([]byte(b), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(ca.Input, cb.Input, func(x, y Ref) bool { return x.Hash == y.Hash }) {
		t.Errorf("moving cache_control changed item hashes")
	}
	if ca.Input[1].Cache == nil || ca.Input[2].Cache != nil || cb.Input[1].Cache != nil || cb.Input[2].Cache == nil {
		t.Errorf("cache markers not kept on the references")
	}
	if removed, added := Diff(ca.Input, cb.Input); len(removed)+len(added) != 0 {
		t.Errorf("Diff = -%d +%d, want no change", len(removed), len(added))
	}
	for _, tc := range []struct {
		refs  []Ref
		items []Item
		want  string
	}{
		{ca.Input, ia, `{"messages":[{"content":[{"cache_control":{"type":"ephemeral"},"text":"one","type":"text"},{"text":"two","type":"text"}],"role":"user"}]}`},
		{cb.Input, ib, `{"messages":[{"content":[{"text":"one","type":"text"},{"cache_control":{"type":"ephemeral"},"text":"two","type":"text"}],"role":"user"}]}`},
	} {
		got, err := Rebuild(tc.refs, itemMap(tc.items))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("Rebuild = %s, want %s", got, tc.want)
		}
	}
}

func TestSplitResponse(t *testing.T) {
	stream := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"content":[]}}`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hm"}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`,
		`data: {"type":"content_block_stop","index":0}`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t","name":"Bash","input":{}}}`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"command\": \"ls\"}"}}`,
		`data: {"type":"content_block_stop","index":1}`,
		`data: {"type":"error","error":{"type":"overloaded_error"}}`,
	}, "\n")
	tests := []struct {
		name, body, want string
		paths            []string
	}{
		{
			name:  "stream",
			body:  stream,
			want:  `{"content":[{"signature":"sig","thinking":"hm","type":"thinking"},{"id":"t","input":{"command":"ls"},"name":"Bash","type":"tool_use"}],"events":[{"error":{"type":"overloaded_error"},"type":"error"}]}`,
			paths: []string{"message content/0", "tool_use content/1", "other events/0"},
		},
		{
			name:  "json message",
			body:  `{"type":"message","content":[{"type":"text","text":"hi"}],"usage":{}}`,
			want:  `{"content":[{"text":"hi","type":"text"}]}`,
			paths: []string{"message content/0"},
		},
		{
			name:  "json error",
			body:  `{"type":"error","error":{"type":"rate_limit_error"}}`,
			want:  `{"error":{"type":"rate_limit_error"},"type":"error"}`,
			paths: []string{"other "},
		},
		{
			name:  "not json",
			body:  `<html>bad gateway</html>`,
			want:  `"<html>bad gateway</html>"`,
			paths: []string{"other "},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, items, err := Split([]byte(`{}`), []byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			if got := paths(c.Output); !slices.Equal(got, tt.paths) {
				t.Errorf("output refs = %q, want %q", got, tt.paths)
			}
			got, err := Rebuild(c.Output, itemMap(items))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("Rebuild = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestDiff(t *testing.T) {
	r := func(hs ...string) []Ref {
		var refs []Ref
		for _, h := range hs {
			refs = append(refs, Ref{Hash: h})
		}
		return refs
	}
	tests := []struct {
		name           string
		a, b           []Ref
		removed, added []string
	}{
		{"same", r("x", "y"), r("x", "y"), nil, nil},
		{"compaction", r("s", "m1", "m2", "m3"), r("s", "sum"), []string{"m1", "m2", "m3"}, []string{"sum"}},
		{"edit", r("s", "old", "t"), r("s", "new", "t"), []string{"old"}, []string{"new"}},
		{"repeat counted", r("x", "x"), r("x"), []string{"x"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			removed, added := Diff(tt.a, tt.b)
			h := func(refs []Ref) []string {
				var out []string
				for _, r := range refs {
					out = append(out, r.Hash)
				}
				return out
			}
			if !slices.Equal(h(removed), tt.removed) || !slices.Equal(h(added), tt.added) {
				t.Errorf("Diff = -%v +%v, want -%v +%v", h(removed), h(added), tt.removed, tt.added)
			}
		})
	}
}

func TestRebuildMissingItem(t *testing.T) {
	c, _, err := Split([]byte(`{"system":"x"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Rebuild(c.Input, nil); err == nil {
		t.Error("Rebuild with no items succeeded")
	}
}

func BenchmarkSplit(b *testing.B) {
	var msgs []string
	for i := range 200 {
		msgs = append(msgs, `{"role":"user","content":[{"type":"tool_result","tool_use_id":"t`+strings.Repeat("x", i%7)+`","content":"`+strings.Repeat("data ", 200)+`"}]}`)
	}
	body := []byte(`{"model":"m","messages":[` + strings.Join(msgs, ",") + `]}`)
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		if _, _, err := Split(body, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func TestCanonicalTrailingData(t *testing.T) {
	for _, in := range []string{"{}tail", "{} {}", "{}]"} {
		if _, err := Canonical([]byte(in)); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
}

func TestUnterminatedInput(t *testing.T) {
	const prefix = `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","input":{}}}
data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"n\":"}}
`
	const end = `data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"47}"}}
`
	for _, tt := range []struct{ stream, input string }{{prefix, `"{\"n\":"`}, {prefix + end, `{"n":47}`}} {
		blocks, rest, err := assemble([]byte(tt.stream))
		if err != nil || len(blocks) != 1 || len(rest) != 1 {
			t.Fatalf("assemble = %v, %v, %v", blocks, rest, err)
		}
		got, _ := encode(blocks[0].(map[string]any)["input"])
		if string(got) != tt.input || rest[0].(map[string]any)["type"] != "incomplete_tool_input" {
			t.Errorf("input = %s, events = %v", got, rest)
		}
	}
}

package ccredact

import (
	"crypto/rand"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tmc/cc/ccredact/internal/examplegen"
	"golang.org/x/tools/txtar"
)

const corpusHome = "/home/redact-test"

type corpusCase struct {
	name, input, want string
}

// Each input in an archive is followed by a file named want/<input>.
func readCorpus(t *testing.T) []corpusCase {
	t.Helper()
	paths, err := filepath.Glob("testdata/redact/*.txtar")
	if err != nil || len(paths) == 0 {
		t.Fatalf("read corpus: %v (%d archives)", err, len(paths))
	}
	var cases []corpusCase
	for _, p := range paths {
		a, err := txtar.ParseFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if len(a.Files) == 0 || len(a.Files)%2 != 0 {
			t.Fatalf("%s: expected input/output pairs", p)
		}
		for i := 0; i < len(a.Files); i += 2 {
			in, want := a.Files[i], a.Files[i+1]
			if want.Name != "want/"+in.Name {
				t.Fatalf("%s: expected output for %s, got %s", p, in.Name, want.Name)
			}
			name := strings.TrimSuffix(filepath.Base(p), ".txtar") + "/" + in.Name
			input, err := examplegen.Expand(string(in.Data))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			cases = append(cases, corpusCase{name, input, string(want.Data)})
		}
	}
	return cases
}

func (c corpusCase) redact(t *testing.T, x Redactor, in string) (string, int) {
	t.Helper()
	switch filepath.Ext(c.name) {
	case ".txt":
		out, hits := x.String(in)
		return out, hits.Total()
	case ".jsonl":
		transcript := Transcript{Redactor: x}
		var out strings.Builder
		var n int
		for line := range strings.Lines(in) {
			raw := json.RawMessage(strings.TrimSpace(line))
			if !json.Valid(raw) {
				t.Fatalf("%s: invalid corpus JSON", c.name)
			}
			data, hits := transcript.JSON(raw)
			out.Write(data)
			out.WriteByte('\n')
			n += hits.Total()
		}
		return out.String(), n
	}
	t.Fatalf("%s: unknown corpus format", c.name)
	return "", 0
}

// Compare JSON values independently of their layout. Keep the number lexemes
// so a rounded integer or an exponent outside float64's range fails the test.
func (c corpusCase) comparable(t *testing.T, in string) string {
	t.Helper()
	if !strings.HasSuffix(c.name, ".jsonl") {
		return in
	}
	var out strings.Builder
	for line := range strings.Lines(in) {
		if !json.Valid([]byte(line)) {
			t.Fatalf("%s: invalid JSON output", c.name)
		}
		d := json.NewDecoder(strings.NewReader(line))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(&out).Encode(v); err != nil {
			t.Fatal(err)
		}
	}
	return out.String()
}

func TestCorpus(t *testing.T) {
	x := Redactor{Home: corpusHome}
	for _, c := range readCorpus(t) {
		t.Run(c.name, func(t *testing.T) {
			out, hits := c.redact(t, x, c.input)
			if c.comparable(t, out) != c.comparable(t, c.want) {
				t.Errorf("redaction = %q, want %q", out, c.want)
			}
			if c.input == c.want && hits != 0 {
				t.Errorf("negative corpus recorded %d hits", hits)
			}
			again, hits := c.redact(t, x, out)
			if again != out || hits != 0 {
				t.Errorf("second pass = %q, %d hits; want identical bytes, zero hits", again, hits)
			}
		})
	}
}

func TestCorpusMutations(t *testing.T) {
	cases := readCorpus(t)
	builtin := Builtin()
	x := Redactor{Rules: builtin, Home: corpusHome}

	// Expand the cases once and pass the exact same inputs and golden outputs
	// to each mutant. A broken baseline must never count as a killed mutant.
	for _, c := range cases {
		out, _ := c.redact(t, x, c.input)
		if c.comparable(t, out) != c.comparable(t, c.want) {
			t.Fatalf("builtin redactor fails %s", c.name)
		}
	}
	check := func(t *testing.T, id string, mutant Redactor) {
		t.Helper()
		var failed []string
		for _, c := range cases {
			out, _ := c.redact(t, mutant, c.input)
			if c.comparable(t, out) != c.comparable(t, c.want) {
				failed = append(failed, c.name)
			}
		}
		if len(failed) == 0 {
			t.Fatalf("surviving mutant: removed %s", id)
		}
		t.Logf("KILLED remove %s: %s", id, strings.Join(failed, ", "))
	}
	for i, r := range builtin.list {
		t.Run(r.id, func(t *testing.T) {
			rules := *builtin
			rules.list = slices.Concat(builtin.list[:i], builtin.list[i+1:])
			check(t, r.id, Redactor{Rules: &rules, Home: corpusHome})
		})
	}
	t.Run("home", func(t *testing.T) {
		check(t, "home", Redactor{Rules: builtin})
	})
}

func TestOutputLeak(t *testing.T) {
	// The control and the canary travel in the same field. Dropping the
	// field or the record must not make the leak test pass.
	fields := []struct {
		name, record string
	}{
		{"title", `{"type":"custom-title","customTitle":"VALUE"}`},
		{"cwd", `{"type":"system","cwd":"/work/VALUE"}`},
		{"text", `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"VALUE"}]}}`},
		{"tool-input", `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"Write","id":"w","input":{"file_path":"out","content":"VALUE"}}]}}`},
		{"tool-result", `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"w","content":"VALUE"}]}}`},
	}
	type probe struct{ field, input, canary, control string }
	var probes []probe
	for _, f := range fields {
		canary := strings.ToLower(rand.Text())
		control := strings.ToLower(rand.Text())
		value := "sk-" + canary + " " + control
		probes = append(probes, probe{f.name, strings.Replace(f.record, "VALUE", value, 1), canary, control})
	}

	scan := func(redact func(json.RawMessage) (json.RawMessage, Counts)) []string {
		var leaks []string
		for _, p := range probes {
			out, _ := redact(json.RawMessage(p.input))
			if !json.Valid(out) || !strings.Contains(string(out), p.control) {
				t.Fatalf("missing record or positive control in %s", p.field)
			}
			if strings.Contains(strings.ToLower(string(out)), p.canary) {
				leaks = append(leaks, p.field)
			}
		}
		return leaks
	}
	var transcript Transcript
	if leaks := scan(transcript.JSON); len(leaks) != 0 {
		t.Fatalf("redacted output leaked in %v", leaks)
	}
	identity := func(raw json.RawMessage) (json.RawMessage, Counts) { return raw, nil }
	leaks := scan(identity)
	if len(leaks) != len(probes) {
		t.Fatalf("identity exposed %d of %d planted canaries", len(leaks), len(probes))
	}
	t.Logf("KILLED identity: leak test found %d/%d canaries (%s); all controls present", len(leaks), len(probes), strings.Join(leaks, ", "))
}

package ccstore_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc/ccstore"
)

func ExampleCheck() {
	marker := []byte(`{"schema":"seshi/layout/1","trace_schema":"seshi/trace/1","deployment_id":"demo","created_by":"cc","created_at":"2026-01-01T00:00:00Z"}`)
	fmt.Println(ccstore.Check(marker))
	// Output: <nil>
}

func TestCheckObjects(t *testing.T) {
	required := map[string]string{
		"layout":   "schema trace_schema deployment_id created_at created_by",
		"envelope": "schema source source_id format session_key payload caller owner owner_basis idempotency_key received_at",
		"change":   "schema kind at owner archive_id session_id format content_hash writer",
		"metadata": "schema owner archive_id session_id format status traces writer owner_basis visibility created_at updated_at",
		"trace":    "schema content_hash source format session_id started_at ended_at records events metadata",
	}
	files, err := filepath.Glob("testdata/objects/*.json")
	if err != nil || len(files) != 12 {
		t.Fatalf("objects: got %d files, err %v", len(files), err)
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := ccstore.Check(data); err != nil {
				t.Fatalf("published object: %v", err)
			}
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(data, &obj); err != nil {
				t.Fatal(err)
			}
			kind, _, _ := strings.Cut(filepath.Base(file), ".")
			fields, ok := required[kind]
			if !ok {
				t.Fatalf("unknown fixture kind %q", kind)
			}
			for _, k := range strings.Fields(fields) {
				t.Run("without_"+k, func(t *testing.T) {
					bad := maps.Clone(obj)
					delete(bad, k)
					rejectObject(t, bad)
				})
			}
			t.Run("extra", func(t *testing.T) {
				obj["extra"] = json.RawMessage("true")
				rejectObject(t, obj)
			})
		})
	}
}

func rejectObject(t *testing.T, obj map[string]json.RawMessage) {
	t.Helper()
	data, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := ccstore.Check(data); err == nil {
		t.Fatal("Check accepted invalid object")
	}
}

func TestCheckFields(t *testing.T) {
	tests := []struct {
		name, file, before, after string
		valid                     bool
	}{
		{"marker v2", "layout", "seshi/layout/1", "seshi/layout/2", true},
		{"unknown schema", "layout", "seshi/layout/1", "seshi/layout/12", false},
		{"invalid date", "layout", "2026-11-14", "2026-11-31", false},
		{"lowercase timestamp", "layout", "14T09:00:00.000Z", "14t09:00:00.000z", true},
		{"single digit hour", "layout", "T09:", "T9:", false},
		{"comma fraction", "layout", "00.000Z", "00,000Z", false},
		{"out of range minute offset", "layout", "00.000Z", "00.000+01:60", false},
		{"duplicate nested property", "metadata.stored", `"counts": {`, `"counts": null, "counts": {`, false},
		{"out of range offset", "layout", "00.000Z", "00.000+24:00", false},
		{"open trace metadata", "trace.claude-code", `"metadata": {`, `"metadata": {"cc":{"version":1},`, true},
		{"closed trace event", "trace.claude-code", `"index": 0,`, `"index": 0,"cc":{},`, false},
		{"wrong record variant", "trace.claude-code", `"role": "user",`, `"role":"tool",`, false},
		{"missing nested property", "trace.claude-code", `"name": "Read",`, "", false},
		{"wrong oneOf", "envelope.spans", `"kind": "spans",`, `"kind":"log",`, false},
		{"null union arm", "change.published", `"content_hash": "02c00844e3840c6ba88c3e000805f52881ec34a7db8156e1d55ead27a302d8af"`, `"content_hash": null`, true},
		{"wrong hash", "metadata.stored", `"3333333333333333333333333333333333333333333333333333333333333333"`, `"0123"`, false},
		{"free-form nested key", "metadata.stored", `"github-token": 1`, `"anything": 9007199254740993`, true},
		{"large fractional count", "metadata.stored", `"github-token": 1`, `"anything": 9007199254740992.5`, false},
		{"negative count", "metadata.stored", `"github-token": 1`, `"anything": -1`, false},
		{"exponent whole count", "metadata.stored", `"github-token": 1`, `"anything": 1.2e1`, true},
		{"exponent fractional count", "metadata.stored", `"github-token": 1`, `"anything": 12e-1`, false},
		{"invalid label name", "metadata.stored", `"source": "claude-code"`, `"source":"claude-code","labels":{"Bad Label":"yes"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "objects", tt.file+".json"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), tt.before) {
				t.Fatalf("fixture lacks %q", tt.before)
			}
			err = ccstore.Check([]byte(strings.Replace(string(data), tt.before, tt.after, 1)))
			if (err == nil) != tt.valid {
				t.Fatalf("Check returned %v, want valid=%t", err, tt.valid)
			}
		})
	}
}

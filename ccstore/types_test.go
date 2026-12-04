package ccstore_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tmc/cc/ccstore"
)

func TestObjectRoundTrip(t *testing.T) {
	files, err := filepath.Glob("testdata/objects/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("object fixtures: %v (%d files)", err, len(files))
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			kind, _, _ := strings.Cut(filepath.Base(file), ".")
			var object any
			switch kind {
			case "layout":
				object = new(ccstore.Marker)
			case "metadata":
				object = new(ccstore.Metadata)
			case "trace":
				object = new(ccstore.Trace)
			case "change":
				object = new(ccstore.Change)
			case "envelope":
				object = new(ccstore.Envelope)
			default:
				t.Fatalf("unknown fixture %s", file)
			}
			roundTrip(t, data, object)
		})
	}
}

func TestOptionalEventFields(t *testing.T) {
	for _, fields := range []string{"", `,"tool_call_id":"","tool_name":"","ok":false,"size":{"chars":0,"bytes":0}`} {
		roundTrip(t, []byte(`{"index":0,"role":"tool_result","text":"","timestamp":null`+fields+`}`), new(ccstore.Event))
	}
}

func roundTrip(t *testing.T, data []byte, object any) {
	t.Helper()
	if err := json.Unmarshal(data, object); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	asValue := func(b []byte) any {
		var v any
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if !reflect.DeepEqual(asValue(data), asValue(out)) {
		t.Errorf("roundtrip changed %s\ninto %s", data, out)
	}
}

func Example() {
	marker := ccstore.Marker{
		Schema: "seshi/layout/1", TraceSchema: "seshi/trace/1", DeploymentID: "demo",
		CreatedAt: "2026-01-01T00:00:00Z", CreatedBy: "cc",
	}
	b, err := json.Marshal(marker)
	if err != nil {
		panic(err)
	}
	fmt.Println(string(b))
	// Output: {"schema":"seshi/layout/1","trace_schema":"seshi/trace/1","deployment_id":"demo","created_at":"2026-01-01T00:00:00Z","created_by":"cc"}
}

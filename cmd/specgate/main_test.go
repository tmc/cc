package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const spec = "# Spec\n\nThe service stores widgets.\n"

func specHash() string {
	sum := sha256.Sum256([]byte(spec))
	return hex.EncodeToString(sum[:])
}

// setup writes the spec, an optional sidecar and a scripted review into a
// temporary directory and returns the spec path and the script path.
func setup(t *testing.T, review, sidecar string) (specPath, script string) {
	t.Helper()
	dir := t.TempDir()
	specPath = filepath.Join(dir, "spec.md")
	if err := os.WriteFile(specPath, []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	if sidecar != "" {
		if err := os.WriteFile(specPath+".specgate.json", []byte(sidecar), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script = filepath.Join(dir, "review.txt")
	if err := os.WriteFile(script, []byte(review), 0o644); err != nil {
		t.Fatal(err)
	}
	return specPath, script
}

func TestGate(t *testing.T) {
	h := specHash()
	clean := `{"spec_sha256":"` + h + `","complete":true,"blockers":[]}`
	fenced := "```json\n" + clean + "\n```\n"
	one := `{"spec_sha256":"` + h + `","blockers":[{"id":"B1","severity":"blocker","location":"§1","claim":"no retention policy","required_change":"state retention"}],"complete":true}`
	minor := `{"spec_sha256":"` + h + `","blockers":[{"id":"M1","severity":"minor","location":"§1","claim":"typo","required_change":"fix"}],"complete":true}`
	tests := []struct {
		name    string
		review  string
		sidecar string
		args    []string
		want    int
	}{
		{"clean", `{"spec_sha256":"` + h + `","blockers":[],"complete":true}`, "", nil, 0},
		{"fenced in prose", "Here is my review.\n```json\n" + `{"spec_sha256":"` + h + `","blockers":[],"complete":true}` + "\n```\n", "", nil, 0},
		{"two reviews", clean + one, "", nil, 2},
		{"two fences", fenced + fenced, "", nil, 2},
		{"trailing garbage", clean + "tail", "", nil, 2},
		{"missing blockers", strings.Replace(clean, `,"blockers":[]`, "", 1), "", nil, 2},
		{"null blockers", strings.Replace(clean, "[]", "null", 1), "", nil, 2},
		{"json clean", clean, "", []string{"-json"}, 0},
		{"json blocked", one, "", []string{"-json"}, 1},
		{"unresolved blocker", one, "", nil, 1},
		{"resolved blocker", one, `{"spec_sha256":"` + h + `","resolutions":{"B1":"retention is out of scope; see ops spec"}}`, nil, 0},
		{"empty resolution", one, `{"spec_sha256":"` + h + `","resolutions":{"B1":"  "}}`, nil, 1},
		{"resolution for an older spec", one, `{"spec_sha256":"0000","resolutions":{"B1":"done"}}`, nil, 1},
		{"minor below fail-on", minor, "", nil, 0},
		{"minor at fail-on minor", minor, "", []string{"-fail-on", "minor"}, 1},
		{"empty output", "", "", nil, 2},
		{"whitespace output", " \n\t\n", "", nil, 2},
		{"unparseable", "I think the spec is fine.", "", nil, 2},
		{"truncated json", `{"spec_sha256":"` + h + `","blockers":[{"id":"B1","severity":"blocker"`, "", nil, 2},
		{"no complete marker", `{"spec_sha256":"` + h + `","blockers":[]}`, "", nil, 2},
		{"review of another spec", `{"spec_sha256":"abc","blockers":[],"complete":true}`, "", nil, 2},
		{"blocker without id", `{"spec_sha256":"` + h + `","blockers":[{"severity":"blocker"}],"complete":true}`, "", nil, 2},
		{"unknown severity", `{"spec_sha256":"` + h + `","blockers":[{"id":"B1","severity":"nit"}],"complete":true}`, "", nil, 2},
		{"unknown field", `{"spec_sha256":"` + h + `","blockers":[],"complete":true,"verdict":"pass"}`, "", nil, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			specPath, script := setup(t, tt.review, tt.sidecar)
			args := append([]string{"-reviewer", "script:" + script}, tt.args...)
			args = append(args, specPath)
			var out, errb bytes.Buffer
			got := run(args, &out, &errb)
			if len(tt.args) > 0 && tt.args[0] == "-json" && !json.Valid(out.Bytes()) {
				t.Errorf("invalid JSON %q", out.String())
			}
			if got != tt.want {
				t.Errorf("exit = %d, want %d\nstdout: %s\nstderr: %s", got, tt.want, out.String(), errb.String())
			}
		})
	}
}

func TestNoReviewer(t *testing.T) {
	specPath, _ := setup(t, "", "")
	var out, errb bytes.Buffer
	if got := run([]string{specPath}, &out, &errb); got != 2 {
		t.Errorf("exit = %d without -reviewer, want 2", got)
	}
}

// TestCommandReviewer runs a shell script as the reviewer. The script
// checks that it was given the spec and the hash on stdin and started in
// an empty directory, then answers.
func TestCommandReviewer(t *testing.T) {
	specPath, _ := setup(t, "", "")
	dir := filepath.Dir(specPath)
	sh := filepath.Join(dir, "goldfish.sh")
	body := `#!/bin/sh
in=$(cat)
case "$in" in *"The service stores widgets."*) ;; *) echo "no spec on stdin" >&2; exit 3;; esac
case "$in" in *"` + specHash() + `"*) ;; *) echo "no hash on stdin" >&2; exit 3;; esac
[ -z "$(ls -A .)" ] || { echo "cwd not empty" >&2; exit 3; }
printf '{"spec_sha256":"%s","blockers":[],"complete":true}\n' "` + specHash() + `"
`
	if err := os.WriteFile(sh, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if got := run([]string{"-reviewer", sh, specPath}, &out, &errb); got != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", got, errb.String())
	}

	fail := filepath.Join(dir, "fail.sh")
	if err := os.WriteFile(fail, []byte("#!/bin/sh\nprintf '{\"spec_sha256\":\"x\",\"blockers\":[],\"complete\":true}'\nexit 4\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	errb.Reset()
	if got := run([]string{"-reviewer", fail, specPath}, &out, &errb); got != 2 {
		t.Errorf("exit = %d for a reviewer that exits 4, want 2", got)
	}
	if !strings.Contains(errb.String(), "exit status 4") {
		t.Errorf("stderr = %q, want the reviewer's exit status", errb.String())
	}
}

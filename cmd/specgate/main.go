package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// A Blocker is one problem the reviewer found.
type Blocker struct {
	ID             string `json:"id"`
	Severity       string `json:"severity"`
	Location       string `json:"location"`
	Claim          string `json:"claim"`
	RequiredChange string `json:"required_change"`
}

// A Review is the reviewer's whole answer.
type Review struct {
	SpecSHA256 string    `json:"spec_sha256"`
	Blockers   []Blocker `json:"blockers"`
	Complete   bool      `json:"complete"`
}

// Resolutions is the sidecar file the author keeps beside the spec.
type Resolutions struct {
	SpecSHA256  string            `json:"spec_sha256"`
	Resolutions map[string]string `json:"resolutions"`
}

var severityRank = map[string]int{"minor": 1, "major": 2, "blocker": 3}

const prompt = `You are reviewing a design spec with no other context. You did not
write it and must not assume anything it does not say. Attack it: find
contradictions, missing requirements, unstated assumptions, untestable
claims, and anything an implementer would have to guess.

Reply with exactly one JSON object and nothing else:

{"spec_sha256": "%s",
 "blockers": [{"id": "B1", "severity": "blocker|major|minor",
   "location": "section or line", "claim": "what is wrong",
   "required_change": "what the spec must say instead"}],
 "complete": true}

Copy spec_sha256 exactly as given. Use an empty blockers list if you
find nothing. End with "complete": true.

----- SPEC -----
`

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("specgate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	reviewer := fs.String("reviewer", "", "reviewer command, or script:FILE (required)")
	failOn := fs.String("fail-on", "blocker", "lowest severity that blocks: blocker, major, minor")
	timeout := fs.Duration("timeout", 10*time.Minute, "reviewer time limit")
	asJSON := fs.Bool("json", false, "print the parsed review as JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 || *reviewer == "" {
		fmt.Fprintln(stderr, "usage: specgate -reviewer CMD|script:FILE spec.md")
		return 2
	}
	min, ok := severityRank[*failOn]
	if !ok {
		fmt.Fprintf(stderr, "specgate: unknown -fail-on %q\n", *failOn)
		return 2
	}
	specPath := fs.Arg(0)
	spec, err := os.ReadFile(specPath)
	if err != nil {
		fmt.Fprintf(stderr, "specgate: %v\n", err)
		return 2
	}
	sum := sha256.Sum256(spec)
	hash := hex.EncodeToString(sum[:])

	out, err := review(*reviewer, spec, hash, *timeout)
	if err != nil {
		fmt.Fprintf(stderr, "specgate: review: %v\n", err)
		return 2
	}
	rv, err := parseReview(out, hash)
	if err != nil {
		fmt.Fprintf(stderr, "specgate: review: %v\n", err)
		return 2
	}
	res, err := readResolutions(specPath + ".specgate.json")
	if err != nil {
		fmt.Fprintf(stderr, "specgate: %v\n", err)
		return 2
	}
	open := unresolved(rv, res, hash, min)

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rv); err != nil {
			fmt.Fprintf(stderr, "specgate: %v\n", err)
			return 2
		}
	} else {
		fmt.Fprintf(stdout, "spec %s sha256 %s: %d findings, %d unresolved at or above %s\n",
			specPath, hash[:12], len(rv.Blockers), len(open), *failOn)
		for _, b := range open {
			fmt.Fprintf(stdout, "%s [%s] %s: %s\n    change: %s\n", b.ID, b.Severity, b.Location, b.Claim, b.RequiredChange)
		}
	}
	if len(open) > 0 {
		return 1
	}
	return 0
}

// review returns the reviewer's raw output for spec.
func review(reviewer string, spec []byte, hash string, timeout time.Duration) ([]byte, error) {
	if file, ok := strings.CutPrefix(reviewer, "script:"); ok {
		return os.ReadFile(file)
	}
	argv := strings.Fields(reviewer)
	if len(argv) == 0 {
		return nil, errors.New("empty reviewer command")
	}
	// The goldfish starts in an empty directory with only the prompt and
	// the spec on stdin, so it cannot read the author's repository or
	// session.
	dir, err := os.MkdirTemp("", "specgate-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Stdin = io.MultiReader(strings.NewReader(fmt.Sprintf(prompt, hash)), bytes.NewReader(spec))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %s", argv[0], err, strings.TrimSpace(lastLine(stderr.String())))
	}
	return out, nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

var fence = regexp.MustCompile("(?s)```(?:json)?\\s*\n(.*?)```")

// parseReview extracts and checks the reviewer's JSON object.
func parseReview(out []byte, hash string) (*Review, error) {
	text := strings.TrimSpace(string(out))
	if text == "" {
		return nil, errors.New("reviewer printed nothing")
	}
	body := text
	if m := fence.FindStringSubmatchIndex(text); m != nil {
		outside := text[:m[0]] + text[m[1]:]
		if strings.ContainsAny(outside, "{}[]") || strings.Contains(outside, "```") {
			return nil, errors.New("ambiguous fenced review")
		}
		body = text[m[2]:m[3]]
	}
	var rv Review
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rv); err != nil {
		return nil, fmt.Errorf("parse reviewer output: %w", err)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, errors.New("expected exactly one review")
	}
	if rv.Blockers == nil {
		return nil, errors.New("review must include a blockers array")
	}
	if !rv.Complete {
		return nil, errors.New(`reviewer output lacks "complete": true; treating it as cut off`)
	}
	if rv.SpecSHA256 != hash {
		return nil, fmt.Errorf("review echoes spec hash %q, not the current spec's %s", rv.SpecSHA256, hash)
	}
	seen := map[string]bool{}
	for _, b := range rv.Blockers {
		if b.ID == "" {
			return nil, errors.New("blocker with no id")
		}
		if seen[b.ID] {
			return nil, fmt.Errorf("duplicate blocker id %q", b.ID)
		}
		seen[b.ID] = true
		if _, ok := severityRank[b.Severity]; !ok {
			return nil, fmt.Errorf("blocker %s: unknown severity %q", b.ID, b.Severity)
		}
	}
	return &rv, nil
}

func readResolutions(path string) (*Resolutions, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Resolutions{}, nil
	}
	if err != nil {
		return nil, err
	}
	var r Resolutions
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &r, nil
}

// unresolved returns the blockers at or above severity min that lack a
// resolution recorded against the spec with the given hash.
func unresolved(rv *Review, res *Resolutions, hash string, min int) []Blocker {
	var open []Blocker
	for _, b := range rv.Blockers {
		if severityRank[b.Severity] < min {
			continue
		}
		if res.SpecSHA256 == hash && strings.TrimSpace(res.Resolutions[b.ID]) != "" {
			continue
		}
		open = append(open, b)
	}
	sort.SliceStable(open, func(i, j int) bool { return severityRank[open[i].Severity] > severityRank[open[j].Severity] })
	return open
}

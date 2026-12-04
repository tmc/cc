package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/cass/store"
	"github.com/tmc/cc/ccfriction"
)

func validationService(t *testing.T, sessions ...cass.Session) *service.Service {
	t.Helper()
	path := filepath.Join(t.TempDir(), "index.db")
	db, err := store.New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.BatchIndex(t.Context(), sessions); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	svc, err := service.New(service.Config{DBPath: path, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	return svc
}

func validationRows(t *testing.T, svc *service.Service, path string) map[[2]string]validationScore {
	t.Helper()
	var buf bytes.Buffer
	if err := validateFriction(t.Context(), svc, path, true, &buf); err != nil {
		t.Fatal(err)
	}
	rows := make(map[[2]string]validationScore)
	decoder := json.NewDecoder(&buf)
	for {
		var row validationScore
		err := decoder.Decode(&row)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		key := [2]string{row.Harness, row.Signal}
		if _, ok := rows[key]; ok {
			t.Fatalf("duplicate result: %v", key)
		}
		rows[key] = row
	}
	return rows
}

func TestValidateFrictionFixture(t *testing.T) {
	entries, err := cc.ReadFile(t.Context(), "../ccerr/testdata/retried-bash.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	svc := validationService(t, cass.Session{
		ID: "synthetic-a", Agent: "claude-code", Friction: ccfriction.FromEntries("claude-code", entries),
	})
	rows := validationRows(t, svc, "testdata/friction-labels.jsonl")
	for _, signal := range []string{"failed", "ok", "retry", "recovery"} {
		row := rows[[2]string{"claude-code", signal}]
		if row.TP != 1 || row.FP != 0 || row.FN != 0 || row.Status != "not validated" {
			t.Errorf("%s: %+v", signal, row)
		}
	}
	var table bytes.Buffer
	if err := validateFriction(t.Context(), svc, "testdata/friction-labels.jsonl", false, &table); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(strings.Fields(table.String()), " "); !strings.Contains(got, "failed 1 1 0 0 1/1 1/1 not validated") {
		t.Errorf("unexpected table:\n%s", table.String())
	}
}

func writeValidationLabels(t *testing.T, labels string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "labels.jsonl")
	if err := os.WriteFile(path, []byte(labels), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestValidateFrictionThreshold(t *testing.T) {
	// Include a missed correction in each harness and a false positive
	// on both an explicitly negative entry and an unlabelled entry.
	var labels strings.Builder
	var sessions []cass.Session
	for _, tt := range []struct {
		agent string
		n     int
	}{{"codex-cli", 19}, {"claude-code", 20}} {
		s := cass.Session{ID: "synthetic-" + tt.agent, Agent: tt.agent}
		for i := range tt.n {
			id := fmt.Sprintf("prompt-%d", i)
			fmt.Fprintf(&labels, "{\"session_id\":%q,\"entry_uuid\":%q,\"signals\":[\"correction_heuristic\"]}\n", s.ID, id)
			if i > 0 {
				s.Friction = append(s.Friction, ccfriction.Event{Kind: "correction_heuristic", EntryUUID: id})
			}
		}
		fmt.Fprintf(&labels, "{\"session_id\":%q,\"entry_uuid\":\"negative\",\"signals\":[]}\n", s.ID)
		for _, id := range []string{"negative", "spurious"} {
			s.Friction = append(s.Friction, ccfriction.Event{Kind: "correction_heuristic", EntryUUID: id})
		}
		sessions = append(sessions, s)
	}

	rows := validationRows(t, validationService(t, sessions...), writeValidationLabels(t, labels.String()))
	if len(rows) != 22 {
		t.Fatalf("got %d rows, want 11 signals per harness", len(rows))
	}
	for _, tt := range []struct {
		agent  string
		tp     int
		status string
	}{{"codex-cli", 18, "not validated"}, {"claude-code", 19, "scored"}} {
		got := rows[[2]string{tt.agent, "correction_heuristic"}]
		if got.Positives != tt.tp+1 || got.TP != tt.tp || got.FN != 1 || got.FP != 2 || got.Status != tt.status ||
			got.Precision != (ccfriction.Rate{Numerator: tt.tp, Denominator: tt.tp + 2}) || got.Recall != (ccfriction.Rate{Numerator: tt.tp, Denominator: tt.tp + 1}) {
			t.Errorf("%s: %+v", tt.agent, got)
		}
		zero := rows[[2]string{tt.agent, "interrupt"}]
		if zero.Status != "not validated" || zero.Recall != (ccfriction.Rate{}) || zero.Precision != (ccfriction.Rate{}) {
			t.Errorf("zero support: %+v", zero)
		}
	}
}

func TestValidateFrictionEmptySession(t *testing.T) {
	svc := validationService(t, cass.Session{ID: "measured", Agent: "claude-code", Friction: []ccfriction.Event{}},
		cass.Session{ID: "unmeasured", Agent: "claude-code"})
	path := writeValidationLabels(t, `{"session_id":"measured","entry_uuid":"uuid","signals":["interrupt"]}`)
	got := validationRows(t, svc, path)[[2]string{"claude-code", "interrupt"}]
	if got.TP != 0 || got.FP != 0 || got.FN != 1 {
		t.Fatalf("measured session with no predictions: %+v", got)
	}
	for _, id := range []string{"missing", "unmeasured"} {
		path := writeValidationLabels(t, fmt.Sprintf(`{"session_id":%q,"signals":[]}`, id))
		var out bytes.Buffer
		if err := validateFriction(t.Context(), svc, path, true, &out); err == nil || out.Len() != 0 {
			t.Errorf("%s: output=%q, error=%v", id, out.String(), err)
		}
	}
}

func TestReadFrictionLabels(t *testing.T) {
	const ok = `{"session_id":"s","tool_use_id":"a","signals":["ok"]}`
	for _, input := range []string{
		"", "null", "{}", ok + "{}", ok + "\n" + ok,
		`{"session_id":"s","tool_use_id":"a","signals":["failed","ok"]}`,
		`{"session_id":"s","tool_use_id":"a","signals":["failed","failed"]}`,
		`{"session_id":"s","tool_use_id":"a","signals":[]}`,
		`{"session_id":"s","entry_uuid":"e","signals":["ok"]}`,
		`{"session_id":"s","entry_uuid":"e","signals":["typo"]}`,
		`{"session_id":"s","entry_uuid":"e","signals":null}`,
		`{"session_id":"s","tool_use_id":"a","entry_uuid":"e","signals":["ok"]}`,
		`{"session_id":"s","typo_id":"a","signals":[]}`,
		`{"session_id":"s","signals":["interrupt"]}`,
		`{"session_id":"s","signals":[]}` + "\n" + ok,
	} {
		if _, err := readFrictionLabels(strings.NewReader(input)); err == nil {
			t.Errorf("accepted invalid labels %q", input)
		}
	}
}

func TestValidateFrictionAmbiguousPrediction(t *testing.T) {
	svc := validationService(t, cass.Session{ID: "s", Agent: "claude-code", Friction: []ccfriction.Event{
		{Kind: "ok", ToolUseID: "a"},
		{Kind: "denied", ToolUseID: "a", IsSidechain: true},
	}})
	path := writeValidationLabels(t, `{"session_id":"s","tool_use_id":"a","signals":["ok"]}`)
	if err := validateFriction(t.Context(), svc, path, true, io.Discard); err == nil || !strings.Contains(err.Error(), "ambiguous identifier") {
		t.Errorf("got %v, want ambiguous identifier", err)
	}
}

package ccthread

import (
	"context"
	"strings"
	"testing"

	"github.com/tmc/cc"
)

func TestRowsSkipsCodeModeToolCalls(t *testing.T) {
	entries, err := cc.ReadFile(context.Background(), "../testdata/repl-session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	rows := Rows(entries, Policy{})
	if len(rows) == 0 {
		t.Fatal("no rows")
	}
	for _, r := range rows {
		if r.Model == "<synthetic>" || strings.Contains(r.Src, "repl_") {
			t.Errorf("row from a virtual entry: %+v", r)
		}
	}
}

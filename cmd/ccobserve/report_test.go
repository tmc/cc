package main

import (
	"encoding/json"
	"testing"
)

func TestPatches(t *testing.T) {
	got := patches(`diff --git a/a b/a
--- a/a
+++ b/a
@@ -2,2 +2,3 @@
 same
--- source
+++ source
+another
@@ -17 +18 @@
-old
+new
diff --git a/b b/b
Binary files a/b and b/b differ
`)
	if len(got) != 2 || got[0].Name != "a" || got[0].Added != 3 || got[0].Deleted != 2 || got[1].Added != 0 || got[1].Lines[0].Kind != "meta" {
		t.Fatalf("patches: %+v", got)
	}
	lines := got[0].Lines
	if lines[1].Old != 2 || lines[3].New != 3 || lines[6].Old != 17 || lines[7].New != 18 {
		t.Errorf("line numbers: %+v", lines)
	}
}

func TestMatchNotes(t *testing.T) {
	p := position{Session: "session", Path: "trace", Offset: 200, Event: "Stop", Turn: "turn"}
	note := func(oid string, pos position) []byte {
		desc, _ := json.Marshal(pos)
		data, _ := json.Marshal(map[string]string{"oid": oid, "description": string(desc)})
		return []byte(oid + "\x00" + string(data) + "\x00\n")
	}
	var h history
	h.add(event{position: p})
	other := p
	other.Turn = "other"
	if err := h.matchNotes(note("one", other)); err != nil || h.Turns[0].OID != "" {
		t.Fatal("matched wrong turn", err)
	}
	if err := h.matchNotes(note("one", p)); err != nil || h.Turns[0].OID != "one" {
		t.Fatal("missed turn", err)
	}
	if err := h.matchNotes(note("two", p)); err == nil {
		t.Error("accepted ambiguous checkpoint")
	}
}

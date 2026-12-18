package store

import (
	"github.com/tmc/cc/cass/trajectory"
	"path/filepath"
	"testing"
)

func TestTrajectoryReferenceKinds(t *testing.T) {
	ctx := t.Context()
	db, err := New(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	call, items, err := trajectory.Split([]byte(`{"system":"same","messages":[{"role":"user","content":"same"}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	call.ID = call.Key()
	if err := db.SaveTrajectoryCalls(ctx, []trajectory.Call{call}, items); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		got, err := db.TrajectoryCall(ctx, call.ID)
		if err != nil {
			t.Fatal(err)
		}
		r := got.Input
		if len(r) != 3 || r[1].Hash != r[2].Hash || r[1].Kind != trajectory.System || r[2].Kind != trajectory.Message {
			t.Fatalf("refs = %+v", r)
		}
	}
	check()
	if _, err := db.db.Exec("ALTER TABLE trajectory_refs DROP COLUMN kind"); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(); err != nil {
		t.Fatal(err)
	}
	check()
}

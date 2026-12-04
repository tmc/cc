package store_test

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/store"
)

func ExampleDB_Memory() {
	db, err := store.New(":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	root := filepath.Join(string(filepath.Separator), "example", "projects")
	f := cass.MemoryFile{Project: "sample", Path: filepath.Join(root, "sample", "memory", "MEMORY.md"),
		Name: "Index", Body: "runbook", ModifiedAt: time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)}
	if err := db.ReplaceMemoryFiles(ctx, root, "sample", []cass.MemoryFile{f}); err != nil {
		log.Fatal(err)
	}
	rows, err := db.Memory(ctx, store.MemoryQuery{Query: "runbook"})
	if err != nil {
		log.Fatal(err)
	}
	for _, row := range rows {
		fmt.Println(row.Name, row.ReadCount, row.Staleness)
	}
	// Output: Index 0 unread
}

func ExampleDB_ReplaceMemoryFiles() {
	db, err := store.New(":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	root := filepath.Join(string(filepath.Separator), "example", "projects")
	// A completed scan with no files removes this project's previous inventory.
	err = db.ReplaceMemoryFiles(context.Background(), root, "sample", nil)
	fmt.Println(err)
	// Output: <nil>
}

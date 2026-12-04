package collector_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass/collector"
)

func ExampleScanMemoryFiles() {
	files, err := collector.ScanMemoryFiles(context.Background(), "testdata/memory-sample")
	if err != nil {
		log.Fatal(err)
	}
	for _, f := range files {
		fmt.Println(f.Project, filepath.Base(f.Path))
	}
	// Output: -demo MEMORY.md
}

func ExampleScanProjectMemory() {
	files, err := collector.ScanProjectMemory(context.Background(), "testdata/memory-sample/-demo")
	if err != nil {
		log.Fatal(err)
	}
	for _, f := range files {
		fmt.Println(f.Name, f.Type)
	}
	// Output: Example index project
}

func ExampleExtractMemoryReads() {
	root, err := filepath.Abs("testdata/memory-sample")
	if err != nil {
		log.Fatal(err)
	}
	entries := []cc.Entry{{
		CWD: filepath.Join(root, "-demo"),
		Message: &cc.Message{Role: "assistant", Content: json.RawMessage(
			`[{"type":"tool_use","name":"Read","id":"r1","input":{"file_path":"memory/MEMORY.md"}}]`)},
	}}
	for _, r := range collector.ExtractMemoryReads(entries, root) {
		fmt.Println(filepath.Base(r.Path), r.Count)
	}
	// Output: MEMORY.md 1
}

func ExampleClaudeCode_MemoryScope() {
	root, err := filepath.Abs("testdata/memory-sample")
	if err != nil {
		log.Fatal(err)
	}
	c := collector.ClaudeCode{Root: root}
	_, project := c.MemoryScope(filepath.Join(root, "-demo", "memory", "MEMORY.md"))
	fmt.Println(project)
	// Output: -demo
}

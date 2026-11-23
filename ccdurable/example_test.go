package ccdurable_test

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/tmc/cc/ccdurable"
)

func Example() {
	dir, _ := os.MkdirTemp("", "ccdurable")
	defer os.RemoveAll(dir)

	l, err := ccdurable.Open(filepath.Join(dir, "log.jsonl"))
	if err != nil {
		log.Fatal(err)
	}
	defer l.Close()
	c := &ccdurable.Conversation{Log: l}

	_, d, _ := c.Submit(ccdurable.Submission{ID: "1", Text: "fix the test"})
	fmt.Println("deliver:", d.Inputs[0].Text)

	st, _, _ := c.Submit(ccdurable.Submission{ID: "2", Text: "then run lint"})
	fmt.Println("while busy:", st.Status)

	d, _ = c.Answer(ccdurable.Entry{Kind: "claude.result", Text: "fixed"}, ccdurable.Usage{})
	fmt.Println("next:", d.Inputs[0].Text)
	// Output:
	// deliver: fix the test
	// while busy: queued
	// next: then run lint
}

func ExampleTranscript() {
	dir, _ := os.MkdirTemp("", "ccdurable")
	defer os.RemoveAll(dir)
	l, _ := ccdurable.Open(filepath.Join(dir, "log.jsonl"))
	defer l.Close()
	for range 5 {
		l.Commit([]ccdurable.Entry{{Kind: "note"}}, nil)
	}

	var t ccdurable.Transcript
	v, _ := l.Watch(0, 2).Next(context.Background())
	t.Merge(v)
	fmt.Println("gaps:", t.Gaps(), "cursor:", t.Cursor())
	t.Fill(l.Entries(0, 0))
	fmt.Println("gaps:", t.Gaps(), "entries:", len(t.Entries()))
	// Output:
	// gaps: [{0 4}] cursor: 5
	// gaps: [] entries: 5
}

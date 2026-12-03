package ccotel_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccotel"
)

func Example() {
	entries, err := cc.ReadFile(context.Background(), "testdata/plain.jsonl")
	if err != nil {
		panic(err)
	}
	var spans bytes.Buffer
	if err := ccotel.Export(entries, ccotel.Options{Harness: "claude-code"}, &spans, nil); err != nil {
		panic(err)
	}
	fmt.Println(strings.Contains(spans.String(), "chat claude-fixture"))
	// Output: true
}

func ExampleExport() {
	entries, err := cc.ReadFile(context.Background(), "testdata/plain.jsonl")
	if err != nil {
		panic(err)
	}
	var items bytes.Buffer
	opts := ccotel.Options{Content: ccotel.Linked, Harness: "claude-code"}
	if err := ccotel.Export(entries, opts, io.Discard, &items); err != nil {
		panic(err)
	}
	fmt.Println(json.Valid(bytes.Split(items.Bytes(), []byte("\n"))[0]))
	// Output: true
}

func exampleArchive() *ccotel.Archive {
	entries, err := cc.ReadFile(context.Background(), "testdata/plain.jsonl")
	if err != nil {
		panic(err)
	}
	var spans, items bytes.Buffer
	if err := ccotel.Export(entries, ccotel.Options{Content: ccotel.Linked}, &spans, &items); err != nil {
		panic(err)
	}
	a, err := ccotel.ReadLinked(&spans, &items)
	if err != nil {
		panic(err)
	}
	return a
}

func ExampleReadLinked() {
	archive := exampleArchive()
	messages, err := archive.Rebuild("synthetic-plain", 0)
	if err != nil {
		panic(err)
	}
	fmt.Println(len(messages))
	// Output: 1
}

func ExampleArchive_Rebuild() {
	messages, err := exampleArchive().Rebuild("synthetic-plain", 0)
	if err != nil {
		panic(err)
	}
	var m struct{ Role, Content string }
	if err := json.Unmarshal(messages[0], &m); err != nil {
		panic(err)
	}
	fmt.Printf("%s: %s\n", m.Role, m.Content)
	// Output: user: private question
}

func ExampleArchive_InputSource() {
	source, err := exampleArchive().InputSource("synthetic-plain", 0)
	if err != nil {
		panic(err)
	}
	fmt.Println(source)
	// Output: transcript
}

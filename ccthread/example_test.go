package ccthread_test

import (
	"context"
	"fmt"
	"strings"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccthread"
)

func Example() {
	const jsonl = `{"type":"user","sessionId":"s1","uuid":"u1","timestamp":"2026-10-28T10:00:00Z","message":{"role":"user","content":"fix the build"}}
{"type":"assistant","sessionId":"s1","uuid":"a1","timestamp":"2026-10-28T10:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"Fixed."}]}}
`
	entries, _ := cc.ReadAll(context.Background(), strings.NewReader(jsonl))
	rows := ccthread.Rows(entries, ccthread.Policy{Author: "ada-id", Name: "ada"})
	for _, r := range rows {
		fmt.Println(r.Key(), r.Kind, r.Text)
	}
	// Output:
	// 00065ee3a0492800-u1 prompt fix the build
	// 00065ee3a0586a40-a1.0 text Fixed.
}

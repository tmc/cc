package cccapture_test

import (
	"fmt"
	"os"

	"github.com/tmc/cc/cccapture"
)

func ExampleSpool_Append() {
	dir, err := os.MkdirTemp("", "capture-example-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)

	spool := cccapture.Spool{Dir: dir}
	err = spool.Append(cccapture.Event{
		Agent: "codex", Event: "Stop", SessionID: "example",
		Transcript: "/example/session.jsonl", CWD: "/example/repo",
	})
	fmt.Println(err)
	// Output: <nil>
}

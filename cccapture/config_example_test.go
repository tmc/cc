package cccapture_test

import (
	"fmt"

	"github.com/tmc/cc/cccapture"
)

func ExampleLookup() {
	d, err := cccapture.Lookup("state.json", "session-1", "")
	if err != nil {
		panic(err)
	}
	fmt.Println(d.Capture, d.Reason)
	// Output: false unknown-cwd
}

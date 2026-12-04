package cccapture_test

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/tmc/cc/cccapture"
)

func Example() {
	p := cccapture.Place{SessionID: "demo", CWD: "/work/demo"}
	d := cccapture.Decide(nil, cccapture.Config{GlobalEnabled: true}, p)
	fmt.Println(d.Capture, d.Reason)
	// Output: true global
}

func ExampleDecide() {
	cfg := cccapture.Config{GlobalEnabled: true, Exclude: []string{"/work/private"}}
	d := cccapture.Decide(nil, cfg, cccapture.Place{CWD: "/work/private/papers"})
	fmt.Println(d.Capture, d.Reason)
	// Output: false exclude
}

func ExampleOpenState() {
	dir, err := os.MkdirTemp("", "capture-example")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	st, err := cccapture.OpenState(filepath.Join(dir, "state.json"))
	if err != nil {
		panic(err)
	}
	fmt.Println(cccapture.Decide(st, cccapture.Config{}, cccapture.Place{CWD: "/work"}))
	// Output: {false global}
}

func ExampleState_SetSession() {
	dir, err := os.MkdirTemp("", "capture-example")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	st, err := cccapture.OpenState(filepath.Join(dir, "state.json"))
	if err != nil {
		panic(err)
	}
	if err := st.SetSession("demo", true); err != nil {
		panic(err)
	}
	p := cccapture.Place{SessionID: "demo", CWD: "/work"}
	fmt.Println(cccapture.Decide(st, cccapture.Config{}, p))
	// Output: {true session}
}

func ExampleState_SetPath() {
	dir, err := os.MkdirTemp("", "capture-example")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	st, err := cccapture.OpenState(filepath.Join(dir, "state.json"))
	if err != nil {
		panic(err)
	}
	if err := st.SetPath("/work/demo", true); err != nil {
		panic(err)
	}
	fmt.Println(cccapture.Decide(st, cccapture.Config{}, cccapture.Place{CWD: "/work/demo/src"}))
	// Output: {true path}
}

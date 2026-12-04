package main

import (
	"os"
	"testing"

	"rsc.io/script"
	"rsc.io/script/scripttest"
)

func TestMain(m *testing.M) {
	if os.Getenv("CCMEMORY_TEST_COMMAND") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestCommand(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"CCMEMORY=" + bin, "CCMEMORY_TEST_COMMAND=1"}
	scripttest.Test(t, t.Context(), script.NewEngine(), env, "testdata/*.txtar")
}

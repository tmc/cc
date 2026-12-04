package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"rsc.io/script"
	"rsc.io/script/scripttest"
)

// The scripts run this test binary as ccredact with an archive file on stdin.
func TestMain(m *testing.M) {
	if path := os.Getenv("CCREDACT_TEST_STDIN"); path != "" {
		f, err := os.Open(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		os.Stdin = f
		main()
		return
	}
	os.Exit(m.Run())
}

func TestScript(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	scripttest.Test(t, t.Context(), script.NewEngine(), []string{"CCREDACT=" + bin}, "testdata/*.txtar")
}

func TestLongFinalRecord(t *testing.T) {
	line := `["` + strings.Repeat("0123456789 ", 10000) + `",9007199254740993]`
	var out bytes.Buffer
	if err := run(nil, strings.NewReader(line), &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if out.String() != line+"\n" {
		t.Errorf("long final record changed")
	}
}

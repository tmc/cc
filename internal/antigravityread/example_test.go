package antigravityread

import (
	"bufio"
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

func ExampleSessionDir() {
	p := "brain/lead/.system_generated/logs/transcript_full.jsonl"
	fmt.Println(SessionDir(p))
	// Output: brain/lead
}

func ExampleSubagentFiles() {
	files, err := SubagentFiles(context.Background(), "../../testdata/antigravity-switch/brain/lead")
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, path := range files {
		fmt.Println(filepath.Base(SessionDir(path)))
	}
	// Output:
	// review
	// worker
}

func ExampleSwarmMember_CoordinatorDir() {
	m, ok := SwarmMembership("../../testdata/antigravity-switch/brain/worker")
	if ok {
		fmt.Println(m.Name, filepath.Base(m.CoordinatorDir()))
	}
	// Output: monitor lead
}

func ExampleResultBody() {
	fmt.Println(ResultBody("Created At: 2026-12-01T19:45:00Z\nDuration: 4s\nok"))
	// Output: ok
}

func ExampleStepDecoder() {
	var d StepDecoder
	steps := []string{
		`{"step_index":3,"type":"USER_INPUT","content":"Hello"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","model":"m","content":"Hi"}`,
	}
	for i, raw := range steps {
		e, err := d.Decode(i, []byte(raw))
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Println(e.Antigravity.StepIndex, e.Type)
	}
	// Output:
	// 3 user
	// 4 assistant
}

func ExampleStepDecoder_Decode() {
	var d StepDecoder
	e, err := d.Decode(0, []byte(`{"step_index":4,"type":"PLANNER_RESPONSE","model":"m"}`))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(e.Antigravity.StepIndex, e.Message.Model)
	// Output: 4 m
}

func ExampleReadTranscript() {
	log := "brain/lead/.system_generated/logs/transcript_full.jsonl"
	sc := bufio.NewScanner(strings.NewReader(`{"type":"USER_INPUT","step_index":0,"content":"hello"}`))
	es, err := ReadTranscript(context.Background(), log, sc)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(es[1].SessionID, es[1].Message.TextContent())
	// Output: ag-lead hello
}

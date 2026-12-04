package service_test

import (
	"context"
	"fmt"
	"log"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/cass/store"
)

func ExampleService_Memory() {
	s, err := service.New(service.Config{DBPath: ":memory:"})
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	files, err := s.Memory(context.Background(), store.MemoryQuery{Project: "sample"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(files))
	// Output: 0
}

func ExampleService_Decisions() {
	s, err := service.New(service.Config{DBPath: ":memory:"})
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	rows, err := s.Decisions(context.Background(), cass.DecisionQuery{SessionID: "sample"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(rows))
	// Output: 0
}

func ExampleService_HasDecisionSource() {
	s, err := service.New(service.Config{DBPath: ":memory:"})
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	ok, err := s.HasDecisionSource(context.Background(), "sample", "subagents/agent-a.jsonl", "e")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(ok)
	// Output: false
}

package service

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/tmc/cc/cass"
)

// exampleFrictionIndex indexes one synthetic Claude Code transcript.
func exampleFrictionIndex() (*Service, string, func()) {
	dir, err := os.MkdirTemp("", "cass-friction-example-")
	if err != nil {
		log.Fatal(err)
	}
	project := filepath.Join(dir, ".claude", "projects", "example")
	if err := os.MkdirAll(project, 0o755); err != nil {
		log.Fatal(err)
	}
	path := filepath.Join(project, "session.jsonl")
	const data = `{"type":"assistant","uuid":"first","message":{"role":"assistant","content":[{"type":"tool_use","name":"Read","id":"tool-1"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		log.Fatal(err)
	}
	svc, err := New(Config{DBPath: filepath.Join(dir, "index.db")})
	if err != nil {
		log.Fatal(err)
	}
	if _, err := svc.IndexRoots(context.Background(), []string{path}); err != nil {
		log.Fatal(err)
	}
	return svc, path, func() { svc.Close(); os.RemoveAll(dir) }
}

func ExampleService_Friction() {
	svc, _, close := exampleFrictionIndex()
	defer close()
	err := svc.Friction(context.Background(), "", func(s cass.FrictionSession) error {
		for _, e := range s.Events {
			fmt.Println(e.Tool, e.Kind)
		}
		return nil
	})
	if err != nil {
		log.Fatal(err)
	}
	// Output: Read unanswered
}

func ExampleService_RefreshFriction() {
	svc, path, close := exampleFrictionIndex()
	defer close()
	n, err := svc.RefreshFriction(context.Background(), path)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(n)
	// Output: 1
}

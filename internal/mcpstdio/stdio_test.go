package mcpstdio

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
)

func TestParseErrorAndNotification(t *testing.T) {
	input := strings.Join([]string{
		"{",
		`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"ignored"}}`,
		`{"jsonrpc":"2.0","id":"<1>","method":"ping"}`,
	}, "\n") + "\n"

	var trace, output bytes.Buffer
	s := Server{
		Trace: &trace,
		Call: func(context.Context, string, json.RawMessage, json.RawMessage) (string, any, error) {
			t.Error("received a tool call from a notification")
			return "", nil, nil
		},
	}
	if err := s.Serve(t.Context(), strings.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}
	if got := trace.String(); got != input {
		t.Errorf("trace = %q, want %q", got, input)
	}
	want := `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"parse error"}}
{"jsonrpc":"2.0","id":"<1>","result":{}}
`
	if got := output.String(); got != want {
		t.Errorf("responses = %q, want %q", got, want)
	}
}

// Each handler needs the other to run before it can return.
func TestConcurrentCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := make(chan struct{}), make(chan struct{})
		s := Server{
			Call: func(_ context.Context, name string, _, _ json.RawMessage) (string, any, error) {
				switch name {
				case "first":
					close(first)
					<-second
				case "second":
					close(second)
					<-first
				default:
					t.Errorf("unexpected tool %q", name)
				}
				return name, nil, nil
			},
		}
		const requests = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"first"}}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"second"}}
`
		var output bytes.Buffer
		if err := s.Serve(t.Context(), strings.NewReader(requests), &output); err != nil {
			t.Fatal(err)
		}

		want := map[int]string{1: "first", 2: "second"}
		for line := range strings.Lines(output.String()) {
			var r struct {
				ID     int
				Result struct{ Content []struct{ Text string } }
			}
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				t.Fatal(err)
			}
			name, ok := want[r.ID]
			if !ok || len(r.Result.Content) != 1 || r.Result.Content[0].Text != name {
				t.Errorf("unexpected response: %s", line)
			}
			delete(want, r.ID)
		}
		if len(want) != 0 {
			t.Fatalf("missing responses for %v", want)
		}
	})
}

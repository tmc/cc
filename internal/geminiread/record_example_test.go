package geminiread_test

import (
	"context"
	"fmt"

	"github.com/tmc/cc/internal/geminiread"
)

func ExampleDecodeMessage() {
	entries, err := geminiread.DecodeMessage([]byte(`{"type":"user","content":"hello"}`))
	if err == nil {
		fmt.Println(entries[0].Message.TextContent())
	}
	// Output: hello
}

func ExampleReadSession() {
	path := "../../ccotel/testdata/gemini/chats/session-sample.json"
	_, id, err := geminiread.ReadSession(context.Background(), path)
	if err == nil {
		fmt.Println(id)
	}
	// Output: gemini-sample
}

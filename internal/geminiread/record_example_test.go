package geminiread_test

import (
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

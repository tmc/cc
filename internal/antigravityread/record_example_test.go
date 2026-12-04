package antigravityread_test

import (
	"fmt"

	"github.com/tmc/cc/internal/antigravityread"
)

func ExampleStepDecoder_Decode() {
	var d antigravityread.StepDecoder
	e, err := d.Decode(0, []byte(`{"type":"USER_INPUT","content":"hello"}`))
	if err == nil {
		fmt.Println(e.Message.TextContent())
	}
	// Output: hello
}

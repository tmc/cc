package ccredact_test

import (
	"encoding/json"
	"fmt"

	"github.com/tmc/cc/ccredact"
)

func ExampleTranscript_JSON() {
	var stream ccredact.Transcript
	stream.JSON(json.RawMessage(`{"message":{"content":[{"type":"tool_use","id":"r","name":"Read","input":{"file_path":".env"}}]}}`))
	raw, counts := stream.JSON(json.RawMessage(`{"message":{"content":[{"type":"tool_result","tool_use_id":"r","content":"unstructured output"}]}}`))
	fmt.Println(string(raw))
	fmt.Println(counts["dotenv"])
	// Output:
	// {"message":{"content":[{"content":"[redacted:withheld]","tool_use_id":"r","type":"tool_result"}]}}
	// 1
}

package trajectory_test

import (
	"fmt"
	"log"

	"github.com/tmc/cc/cass/trajectory"
)

func Example() {
	req := `{"model":"m","system":"be brief","messages":[
		{"role":"user","content":"read a and b"},
		{"role":"assistant","content":[{"type":"tool_use","id":"1","name":"Read","input":{}},{"type":"tool_use","id":"2","name":"Read","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"1","content":"A"},{"type":"tool_result","tool_use_id":"2","content":"B"}]}]}`
	call, items, err := trajectory.Split([]byte(req), nil)
	if err != nil {
		log.Fatal(err)
	}
	for _, r := range call.Input {
		fmt.Printf("%s %q %q\n", r.Kind, r.Role, r.Path)
	}
	fmt.Println(len(items), "items")
	// Output:
	// other "" ""
	// system "" "system"
	// message "user" "messages/0/content"
	// tool_use "assistant" "messages/1/content/0"
	// tool_use "assistant" "messages/1/content/1"
	// tool_result "user" "messages/2/content/0"
	// tool_result "user" "messages/2/content/1"
	// 7 items
}

func ExampleDiff() {
	before := `{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"hello"},{"role":"user","content":"more"}]}`
	after := `{"messages":[{"role":"user","content":"summary: greeted"},{"role":"user","content":"more"}]}`
	a, _, err := trajectory.Split([]byte(before), nil)
	if err != nil {
		log.Fatal(err)
	}
	b, _, err := trajectory.Split([]byte(after), nil)
	if err != nil {
		log.Fatal(err)
	}
	removed, added := trajectory.Diff(a.Input, b.Input)
	for _, r := range removed {
		fmt.Println("-", r.Role, r.Path)
	}
	for _, r := range added {
		fmt.Println("+", r.Role, r.Path)
	}
	// Output:
	// - user messages/0/content
	// - assistant messages/1/content
	// + user messages/0/content
}

func ExampleRebuild() {
	req := `{ "model": "m", "tools": [ {"name": "Read", "cache_control": {"type": "ephemeral"}} ] }`
	call, items, err := trajectory.Split([]byte(req), nil)
	if err != nil {
		log.Fatal(err)
	}
	byHash := make(map[string][]byte)
	for _, it := range items {
		byHash[it.Hash] = it.Body
	}
	body, err := trajectory.Rebuild(call.Input, byHash)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(body))
	// Output: {"model":"m","tools":[{"cache_control":{"type":"ephemeral"},"name":"Read"}]}
}

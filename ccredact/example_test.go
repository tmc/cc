package ccredact_test

import (
	"encoding/json"
	"fmt"

	"github.com/tmc/cc/ccredact"
)

func Example() {
	x := ccredact.Redactor{Home: "/home/me"}
	out, _ := x.String("/home/me/notes for alice@example.org")
	fmt.Println(out)
	// Output: ~/notes for [REDACTED_EMAIL]
}

func ExampleBuiltin() {
	x := ccredact.Redactor{Rules: ccredact.Builtin()}
	out, _ := x.String("Authorization: Bearer example")
	fmt.Println(out)
	// Output: Authorization [REDACTED_TOKEN]
}

func ExampleRedactor_String() {
	out, c := (ccredact.Redactor{}).String("contact alice@example.org")
	fmt.Println(out, c["email"])
	// Output: contact [REDACTED_EMAIL] 1
}

func ExampleRedactor_JSON() {
	raw := json.RawMessage(`{"Authorization":["opaque"],"n":9007199254740993}`)
	out, _ := (ccredact.Redactor{}).JSON(raw)
	fmt.Println(string(out))
	// Output: {"Authorization":["[REDACTED_TOKEN]"],"n":9007199254740993}
}

func ExampleCounts_Total() {
	c := ccredact.Counts{"authorization": 1, "email": 2}
	fmt.Println(c.Total())
	// Output: 3
}

func ExampleRedactor_WithholdFile() {
	x := ccredact.Redactor{}
	fmt.Println(x.WithholdFile("config/.env"))
	fmt.Println(x.WithholdFile("docs/notes.md"))
	// Output:
	// true
	// false
}

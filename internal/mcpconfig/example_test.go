package mcpconfig_test

import (
	"fmt"
	"github.com/tmc/cc/internal/mcpconfig"
)

func ExampleRedact() {
	v := map[string]any{"env": map[string]any{"TOKEN": "private"}}
	fmt.Println(mcpconfig.Redact(v))
	// Output: map[env:map[TOKEN:REDACTED]]
}

func ExampleSensitive() {
	fmt.Println(mcpconfig.Sensitive("access_token"))
	// Output: true
}

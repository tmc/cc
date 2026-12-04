package ccredact

import (
	_ "embed"
	"strings"
)

//go:embed builtin.rules
var builtinText string

var builtin *Rules

func init() {
	rules, err := Parse(strings.NewReader(builtinText))
	if err != nil {
		panic("ccredact: invalid embedded rules: " + err.Error())
	}
	builtin = rules
}

// Builtin returns the shared standard text and tool-result withholding rules.
func Builtin() *Rules {
	return builtin
}

package ccredact_test

import (
	"fmt"
	"strings"

	"github.com/tmc/cc/ccredact"
)

func ExampleParse() {
	rules, err := ccredact.Parse(strings.NewReader(`rule badge
pattern badge=(?P<secret>[0-9]+)
match badge=12345
nomatch badge=guest`))
	if err != nil {
		fmt.Println(err)
		return
	}
	s, counts := (ccredact.Redactor{Rules: rules}).String("badge=345")
	fmt.Println(s, counts["badge"])
	// Output: badge=[redacted:badge] 1
}

func ExampleRules_Merge() {
	local, err := ccredact.Parse(strings.NewReader("rule badge\npattern badge-[0-9]+\nmatch badge-123\nnomatch badge-new"))
	if err != nil {
		fmt.Println(err)
		return
	}
	rules, err := ccredact.Builtin().Merge(local)
	if err != nil {
		fmt.Println(err)
		return
	}
	s, hits := (ccredact.Redactor{Rules: rules}).String("badge-101 for sam@example.org")
	fmt.Println(s, hits.Total())
	// Output: [redacted:badge] for [REDACTED_EMAIL] 2
}

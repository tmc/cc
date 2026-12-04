package examplegen

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

func ExampleExpand() {
	s, err := Expand("token={{gen:alnum32}}")
	fmt.Println(strings.HasPrefix(s, "token="), len(s), err)
	// Output: true 38 <nil>
}

func TestExpand(t *testing.T) {
	for _, tt := range []struct {
		kind string
		re   string
	}{
		{"alnum32", `[a-z0-9]{32}`},
		{"alnum36", `[a-z0-9]{36}`},
		{"upper16", `[A-Z0-9]{16}`},
		{"opaque", `[a-z0-9]{32}`},
		{"private-key", "-----BEGIN PRIVATE KEY-----\n[a-z0-9]{32}\n-----END PRIVATE KEY-----"},
		{"openai-project-key", `sk-proj-[a-z0-9]{32}`},
		{"anthropic-key", `sk-ant-[a-z0-9]{32}`},
		{"openai-key", `sk-[a-z0-9]{32}`},
		{"aws-key", `AKIA[A-Z0-9]{16}`},
		{"github-token", `ghp_[a-z0-9]{36}`},
		{"google-key", `AIza[a-z0-9]{35}`},
		{"slack-token", `xoxb-[a-z0-9]{32}`},
		{"stripe-key", `sk_live_[a-z0-9]{32}`},
		{"jwt", `eyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.[a-z0-9]{32}`},
		{"email", `[a-z0-9]{32}@example\.invalid`},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			tag := "{{gen:" + tt.kind + "}}"
			got, err := Expand(tag + "|" + tag)
			if err != nil {
				t.Fatal(err)
			}
			re := regexp.MustCompile("^" + tt.re + "$")
			a, b, ok := strings.Cut(got, "|")
			if !ok || !re.MatchString(a) || !re.MatchString(b) || a == b {
				t.Error("expansion should contain two distinct values of the requested shape")
			}
		})
	}
}

func TestExpandLiteral(t *testing.T) {
	for _, s := range []string{"", "plain", "{{other:kind}}"} {
		if got, err := Expand(s); got != s || err != nil {
			t.Errorf("Expand(%q) = %q, %v", s, got, err)
		}
	}
}

func TestExpandError(t *testing.T) {
	for _, s := range []string{"{{gen:", "{{gen:}}", "{{gen:unknown}}", "{{gen:alnum32}} {{gen:oops}"} {
		if _, err := Expand(s); err == nil {
			t.Errorf("Expand(%q) succeeded", s)
		}
	}
}

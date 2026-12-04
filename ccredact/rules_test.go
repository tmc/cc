package ccredact

import (
	"errors"
	"strings"
	"testing"
	"testing/iotest"
)

func TestParse(t *testing.T) {
	const valid = "rule example\npattern demo-(?P<secret>[0-9]+)\nmatch demo-1234\nnomatch demo-abcd"
	const withhold = "withhold-file dotenv\nglob .env\nmatch src/.env\nnomatch src/env"
	for _, tt := range []struct {
		name string
		file string
		want string // empty for success
	}{
		{"valid", valid, ""},
		{"empty set", "", ""},
		{"crlf", strings.ReplaceAll(valid, "\n", "\r\n"), ""},
		{"missing header", "pattern secret", "expected a rule header"},
		{"invalid id", strings.Replace(valid, "rule example", "rule bad id", 1), "invalid or reserved rule ID"},
		{"reserved id", strings.Replace(valid, "rule example", "rule home", 1), "invalid or reserved rule ID"},
		{"invalid pattern", strings.Replace(valid, "demo-(?P<secret>[0-9]+)", "[", 1), "invalid pattern"},
		{"missing pattern", "rule missing\nmatch hi\nnomatch bye", "missing pattern"},
		{"missing match", strings.Replace(valid, "match demo-1234\n", "", 1), "needs match and nomatch"},
		{"missing nomatch", strings.TrimSuffix(valid, "\nnomatch demo-abcd"), "needs match and nomatch"},
		{"failing match", strings.Replace(valid, "match demo-1234", "match demo-abcd", 1), "matched false"},
		{"failing nomatch", strings.Replace(valid, "nomatch demo-abcd", "nomatch demo-1234", 1), "matched true"},
		{"unknown generator", strings.Replace(valid, "match demo-1234", "match demo-{{gen:unknown}}", 1), "generator"},
		{"empty match", "rule empty\npattern a*", "empty text"},
		{"boundary match", "rule boundary\npattern x|\\b", "empty text"},
		{"example needs second pass", "rule early\npattern ^readyB$\nmarker done\nmatch readyB\nnomatch readyA\n\nrule late\npattern BBB\nmarker B\nmatch readyBBB\nnomatch A", "needs a second pass"},
		{"duplicate ID", valid + "\n\n" + valid, "duplicate rule ID"},
		{"duplicate pattern", valid + "\npattern demo", "duplicate pattern"},
		{"missing blank", valid + "\n" + valid, "missing blank line"},
		{"unknown keyword", valid + "\nother hello", "unknown keyword"},
		{"marker collision", valid + "\n\nrule other\npattern redacted\nmarker XXX\nmatch redacted\nnomatch clear", "matches a replacement marker"},
		{"bad context", valid + "\ncontext typo", "unknown context"},
		{"unsafe auth marker", "rule auth\npattern (?P<name>auth) token\ncontext authorization\nmarker \"\nmatch auth token\nnomatch abc", "JSON-safe"},
		{"withhold glob", withhold, ""},
		{"bad glob", strings.Replace(withhold, ".env\n", "[\n", 1), "invalid glob"},
		{"missing glob", "withhold-file dotenv\nmatch .env\nnomatch env", "missing pattern or glob"},
		{"glob on text rule", valid + "\nglob .env", "unexpected glob"},
		{"withhold marker collision", withhold + "\n\nrule cleared\npattern withheld\nmatch withheld\nnomatch clear", "matches a replacement marker"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(tt.file))
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Parse returned %v, want error containing %q", err, tt.want)
			}
		})
	}
}

func TestVerbatimExamples(t *testing.T) {
	const file = "# a comment\nrule literal\npattern v= \"(?P<secret>[0-9]+)\" # $\nmatch v= \"123\" # \nmatch v= \"456\" # \nnomatch v= \"456\" #\n"
	r, err := Parse(strings.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	s, c := (Redactor{Rules: r}).String(`v= "999" # `)
	if s != `v= "[redacted:literal]" # ` || c["literal"] != 1 {
		t.Errorf("String = %q, %v", s, c)
	}
}

func TestReadRulesError(t *testing.T) {
	want := errors.New("read failed")
	if _, err := Parse(iotest.ErrReader(want)); !errors.Is(err, want) {
		t.Errorf("Parse: %v, want %v", err, want)
	}
}

func TestMerge(t *testing.T) {
	parse := func(s string) *Rules {
		t.Helper()
		r, err := Parse(strings.NewReader(s))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	a := parse("rule one\npattern AAA\nmarker BBB\nmatch AAA\nnomatch CCC")
	b := parse("rule two\npattern BBB\nmarker CCC\nmatch BBB\nnomatch AAA")
	if _, err := a.Merge(a); err == nil {
		t.Fatal("accepted duplicate IDs")
	}
	if _, err := a.Merge(b); err == nil {
		t.Fatal("accepted cross-set marker collision")
	}
	c := parse("rule three\npattern zzz\nmatch zzz\nnomatch iii")
	ac, err := a.Merge(c)
	if err != nil {
		t.Fatal(err)
	}
	if out, _ := (Redactor{Rules: ac}).String("zzz AAA"); out != "[redacted:three] BBB" {
		t.Errorf("merged String = %q", out)
	}
	if len(a.list) != 1 || len(c.list) != 1 {
		t.Fatal("Merge changed an input")
	}
}

func TestWithholdRules(t *testing.T) {
	rules := Builtin()
	for _, tt := range []struct{ file, command, id string }{
		{"a/.env", "", "dotenv"},
		{"dir/.aws/credentials", "", "aws-credentials-file"},
		{"/deep/nested/.aws/credentials", "", "aws-credentials-file"},
		{".aws/credentials", "", "aws-credentials-file"},
		{".aws/safe/credentials", "", ""},
		{"dir/.env/src", "", ""},
		{`C:\work\.env`, "", "dotenv"},
		{`\\server\share\.aws\credentials`, "", "aws-credentials-file"},
		{`/work/file\.env`, "", ""},
		{"", "gh auth token --hostname example.org", "gh-token"},
		{"", "gh auth status", ""},
	} {
		if got := rules.withhold(tt.file, tt.command); got != tt.id {
			t.Errorf("withhold(%q, %q) = %q, want %q", tt.file, tt.command, got, tt.id)
		}
	}
}

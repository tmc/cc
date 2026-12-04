package ccredact

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"

	"github.com/tmc/cc/ccredact/internal/examplegen"
)

// Rules is an ordered set of compiled redaction rules. Its zero value is
// empty. A rule set can be shared by concurrent redactors.
type Rules struct {
	list []rule
}

type rule struct {
	id, kind   string
	re         *regexp.Regexp
	repl       string
	auth       bool
	credential bool
	globs      []string
	command    *regexp.Regexp
	examples   []ruleExample
}

type ruleExample struct {
	text string
	want bool
}

const withheld = "[redacted:withheld]"

var ruleID = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// Parse reads a rule file and checks its examples before returning the rules.
//
// A stanza starts with "rule ID", "withhold-file ID", or "withhold-command ID".
// IDs use lowercase ASCII letters, digits, and hyphens, start with a letter,
// and must be unique. The ID "home" is reserved for the home-directory rewrite.
// A blank line ends a stanza. Lines starting with # are comments. Other lines
// consist of a keyword, one space, and a verbatim value, including any quotes,
// backslashes, spaces, or # characters.
//
// Text and command rules require one pattern in Go regexp syntax. A text rule
// replaces its match with [redacted:ID]. If the pattern contains a named
// "secret" group, only that group's text is replaced. An optional marker line
// sets a literal replacement. A context line can select "authorization" to
// scrub Authorization fields and preserve a header's named "name" group, or
// "credential" to scrub JSON password and *_TOKEN fields.
//
// A withhold-file stanza accepts one or more glob lines in [path.Match]
// syntax. A glob without slashes matches the basename. A relative glob with
// slashes matches a path suffix. Command patterns match the command text as
// written. A matching call causes [Transcript] to withhold its result.
//
// Every stanza needs at least one match and one nomatch line. Examples may
// use {{gen:KIND}} for fresh synthetic data. Kinds include the built-in API
// key and token IDs, private-key, email, alnum32, alnum36, upper16 and opaque.
// Parse rejects empty matches, failed examples and markers matched by any
// text rule.
func Parse(src io.Reader) (*Rules, error) {
	var rules Rules
	var cur *rule
	sc := bufio.NewScanner(src)
	sc.Buffer(make([]byte, 4096), math.MaxInt)
	for line := 1; sc.Scan(); line++ {
		s := sc.Text()
		if s == "" {
			cur = nil
			continue
		}
		if strings.HasPrefix(s, "#") {
			continue
		}
		key, value, ok := strings.Cut(s, " ")
		if !ok {
			return nil, fmt.Errorf("line %d: expected keyword and value", line)
		}
		if cur == nil {
			switch key {
			case "rule", "withhold-file", "withhold-command":
			default:
				return nil, fmt.Errorf("line %d: expected a rule header", line)
			}
			if !ruleID.MatchString(value) || value == "home" {
				return nil, fmt.Errorf("line %d: invalid or reserved rule ID", line)
			}
			rules.list = append(rules.list, rule{id: value, kind: key})
			cur = &rules.list[len(rules.list)-1]
			continue
		}
		if err := cur.add(key, value); err != nil {
			return nil, fmt.Errorf("line %d, rule %s: %w", line, cur.id, err)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read rules: %w", err)
	}
	for i := range rules.list {
		r := &rules.list[i]
		if r.repl == "" && r.kind == "rule" {
			r.repl = "[redacted:" + r.id + "]"
		}
	}
	return rules.checked()
}

func (r *rule) add(key, value string) error {
	switch key {
	case "match", "nomatch":
		r.examples = append(r.examples, ruleExample{value, key == "match"})
	case "glob":
		if r.kind != "withhold-file" || value == "" {
			return errors.New("unexpected glob")
		}
		if _, err := path.Match(value, ""); err != nil {
			return fmt.Errorf("invalid glob: %w", err)
		}
		r.globs = append(r.globs, value)
	case "pattern":
		if r.kind == "withhold-file" || r.re != nil || r.command != nil {
			return errors.New("unexpected or duplicate pattern")
		}
		re, err := compilePattern(value)
		if err != nil {
			return err
		}
		if r.kind == "rule" {
			r.re = re
		} else {
			r.command = re
		}
	case "marker":
		if r.kind != "rule" || value == "" || r.repl != "" {
			return errors.New("unexpected, empty, or duplicate marker")
		}
		r.repl = value
	case "context":
		if r.kind != "rule" || r.auth || r.credential {
			return errors.New("unexpected or duplicate context")
		}
		switch value {
		case "authorization":
			r.auth = true
		case "credential":
			r.credential = true
		default:
			return errors.New("unknown context")
		}
	default:
		return errors.New("unknown keyword or missing blank line before rule")
	}
	return nil
}

func compilePattern(pattern string) (*regexp.Regexp, error) {
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil, fmt.Errorf("invalid pattern: %w", err)
	}
	if nullable(parsed) {
		return nil, errors.New("pattern can match empty text")
	}
	return regexp.Compile(pattern)
}

// nullable also recognizes zero-width matches that require surrounding text,
// such as a word boundary, which MatchString("") alone would miss.
func nullable(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine,
		syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary,
		syntax.OpNoWordBoundary, syntax.OpStar, syntax.OpQuest:
		return true
	case syntax.OpCapture, syntax.OpPlus:
		return nullable(re.Sub[0])
	case syntax.OpRepeat:
		return re.Min == 0 || nullable(re.Sub[0])
	case syntax.OpAlternate:
		return slices.ContainsFunc(re.Sub, nullable)
	case syntax.OpConcat:
		for _, part := range re.Sub {
			if !nullable(part) {
				return false
			}
		}
		return true
	}
	return false
}

// Merge returns the receiver's rules followed by extra's rules. It checks IDs,
// markers, and examples across the combined set. Both inputs remain unmodified.
func (rules *Rules) Merge(extra *Rules) (*Rules, error) {
	return (&Rules{list: slices.Concat(rules.list, extra.list)}).checked()
}

func (rules *Rules) checked() (*Rules, error) {
	ids := make(map[string]bool)
	markers := make(map[string]bool)
	for _, r := range rules.list {
		if ids[r.id] {
			return nil, fmt.Errorf("duplicate rule ID %s", r.id)
		}
		ids[r.id] = true
		switch {
		case r.re != nil:
			markers[r.repl] = true
			if r.auth && (r.re.SubexpIndex("name") < 0 || strings.ContainsAny(r.repl, "\"\\\t")) {
				return nil, fmt.Errorf("rule %s: authorization context requires name group and JSON-safe marker", r.id)
			}
		case len(r.globs) != 0, r.command != nil:
			markers[withheld] = true
		default:
			return nil, fmt.Errorf("rule %s: missing pattern or glob", r.id)
		}
	}
	for _, r := range rules.list {
		for marker := range markers {
			if r.re != nil && r.re.MatchString(marker) {
				return nil, fmt.Errorf("rule %s matches a replacement marker", r.id)
			}
		}
		if err := rules.checkExamples(r); err != nil {
			return nil, err
		}
	}
	return rules, nil
}

func (rules *Rules) checkExamples(r rule) error {
	var positive, negative bool
	single := Redactor{Rules: &Rules{list: []rule{r}}}
	all := Redactor{Rules: rules}
	for i, ex := range r.examples {
		s, err := examplegen.Expand(ex.text)
		if err != nil {
			return fmt.Errorf("rule %s example %d: %w", r.id, i+1, err)
		}
		var match bool
		if r.re != nil {
			_, hits := single.String(s)
			match = hits.Total() != 0
			out, _ := all.String(s)
			if _, again := all.String(out); again.Total() != 0 {
				return fmt.Errorf("rule %s example %d needs a second pass", r.id, i+1)
			}
		} else {
			match = r.withholds(s)
		}
		if match != ex.want {
			return fmt.Errorf("rule %s example %d: matched %t, want %t", r.id, i+1, match, ex.want)
		}
		positive = positive || ex.want
		negative = negative || !ex.want
	}
	if !positive || !negative {
		return fmt.Errorf("rule %s needs match and nomatch examples", r.id)
	}
	return nil
}

func (rules *Rules) withhold(file, command string) string {
	for _, r := range rules.list {
		if r.kind == "withhold-file" && file != "" && r.withholds(file) ||
			r.kind == "withhold-command" && command != "" && r.withholds(command) {
			return r.id
		}
	}
	return ""
}

func (r rule) withholds(s string) bool {
	if s == "" {
		return false
	}
	if r.command != nil {
		return r.command.MatchString(s)
	}
	// The transcript may come from a different OS than the redactor.
	// A drive or UNC prefix identifies Windows separator semantics.
	drive := len(s) >= 3 && (s[0] >= 'a' && s[0] <= 'z' || s[0] >= 'A' && s[0] <= 'Z') &&
		s[1] == ':' && (s[2] == '\\' || s[2] == '/')
	if drive || strings.HasPrefix(s, `\\`) {
		s = strings.ReplaceAll(s, `\`, "/")
	}
	s = path.Clean(s)
	for _, glob := range r.globs {
		candidate := s
		if !path.IsAbs(glob) {
			// Match the same number of path components as the glob.
			end := len(s)
			for range strings.Count(glob, "/") + 1 {
				i := strings.LastIndexByte(s[:end], '/')
				if i < 0 {
					end = -1
					break
				}
				end = i
			}
			candidate = s[end+1:]
		}
		if ok, _ := path.Match(glob, candidate); ok {
			return true
		}
	}
	return false
}

package ccredact

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

// Redactor applies Rules to text and JSON. A nil Rules field selects [Builtin].
// Set Home to an absolute home directory to rewrite its occurrences to "~".
type Redactor struct {
	Rules *Rules
	Home  string
}

// Counts records the number of substitutions by rule ID. The "home" count is
// the number of home-directory rewrites.
type Counts map[string]int

// Total returns the number of substitutions across all rules.
func (c Counts) Total() int {
	n := 0
	for _, v := range c {
		n += v
	}
	return n
}

func (x Redactor) rules() *Rules {
	if x.Rules != nil {
		return x.Rules
	}
	return Builtin()
}

// WithholdFile reports whether the file's contents should be withheld in full.
func (x Redactor) WithholdFile(path string) bool {
	return x.rules().withhold(path, "") != ""
}

// String redacts s and counts the substitutions made.
func (x Redactor) String(s string) (string, Counts) {
	c := make(Counts)
	return x.text(s, c), c
}

func (x Redactor) text(s string, c Counts) string {
	if s == "" {
		return s
	}
	for _, r := range x.rules().list {
		if r.re == nil {
			continue
		}
		if r.auth {
			s = r.header(s, c)
		}
		s = r.replace(s, c)
	}
	if home := strings.TrimRight(x.Home, `/\`); home != "" && home != "~" {
		if n := strings.Count(s, home); n > 0 {
			s = strings.ReplaceAll(s, home, "~")
			c["home"] += n
		}
	}
	return s
}

// replace substitutes the secret subgroup, or the whole match if the rule
// has no such subgroup. Only changes to the text count as hits.
func (r rule) replace(s string, c Counts) string {
	matches := r.re.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	secret := r.re.SubexpIndex("secret")
	var b strings.Builder
	last := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		repl := r.repl
		if secret >= 0 {
			// Alternatives may capture quoted and unquoted values under
			// the same name.
			start, end = -1, -1
			for i, name := range r.re.SubexpNames()[secret:] {
				j := 2 * (i + secret)
				if name == "secret" && m[j] >= 0 {
					start, end = m[j], m[j+1]
					break
				}
			}
			if start == end {
				continue
			}
		} else if r.auth {
			// Each alternative captures the header name, including any shell
			// quote, and normalizes the separator to a space.
			// Keep a quoted value delimited when punctuation or another
			// token immediately follows it. Dropping the quotes there
			// would make the second pass consume adjacent text.
			if end < len(s) && !strings.ContainsRune(" \t\r\n'\"", rune(s[end])) {
				if q := s[end-1]; q == '\'' || q == '"' {
					repl = string(q) + repl + string(q)
				}
			}
			repl = string(r.re.ExpandString(nil, "${name}", s, m)) + " " + repl
		}
		if s[start:end] == repl {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString(repl)
		last = end
		c[r.id]++
	}
	if b.Len() == 0 && last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

const (
	jsonChar          = `(?:\\.|[^"\\\r\n])`
	jsonStringPattern = `"` + jsonChar + `*"`
	quotedValue       = `(?:` + jsonStringPattern + `|'[^'\r\n]*')`
	tokenValue        = `(?:` + quotedValue + `|[^\s'"]+)`
)

var (
	authJSON = regexp.MustCompile(`(?i)"authorization"\s*:\s*(?:` + jsonStringPattern +
		`|\[\s*` + jsonStringPattern + `(?:\s*,\s*` + jsonStringPattern + `)*\s*\])`)
	jsonValue = regexp.MustCompile(jsonStringPattern)
)

// header handles quoted JSON headers embedded in prose or shell commands.
func (r rule) header(s string, c Counts) string {
	return authJSON.ReplaceAllStringFunc(s, func(header string) string {
		name, values, _ := strings.Cut(header, ":")
		return name + ":" + jsonValue.ReplaceAllStringFunc(values, func(value string) string {
			marker := `"` + r.repl + `"`
			if value == `""` || value == marker {
				return value
			}
			c[r.id]++
			return marker
		})
	})
}

// JSON redacts string values, preserving object keys and number precision.
// If an object has duplicate keys, only the last value for each key is kept.
// It also scrubs opaque strings in recognized credential fields and their
// arrays. For malformed JSON it applies the text rules to the input.
func (x Redactor) JSON(raw json.RawMessage) (json.RawMessage, Counts) {
	return x.json(raw, nil)
}

func (x Redactor) json(raw json.RawMessage, before func(any, Counts)) (json.RawMessage, Counts) {
	if !json.Valid(raw) {
		s, c := x.String(string(raw))
		return json.RawMessage(s), c
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	// Validated above. UseNumber avoids overflow even for large exponents.
	_ = dec.Decode(&v)
	c := make(Counts)
	if before != nil {
		before(v, c)
	}
	v = x.value(v, c, nil)
	out, _ := json.Marshal(v) // v contains only JSON values.
	return out, c
}

func (x Redactor) value(v any, c Counts, field *rule) any {
	switch v := v.(type) {
	case string:
		if field != nil {
			if v != "" && v != field.repl {
				c[field.id]++
				return field.repl
			}
			return v
		}
		return x.text(v, c)
	case []any:
		for i := range v {
			v[i] = x.value(v[i], c, field)
		}
		return v
	case map[string]any:
		for k, e := range v {
			v[k] = x.value(e, c, x.fieldRule(k))
		}
		return v
	default:
		return v
	}
}

func (x Redactor) fieldRule(key string) *rule {
	rules := x.rules()
	for i := range rules.list {
		r := &rules.list[i]
		if r.auth && strings.EqualFold(key, "Authorization") {
			return r
		}
		if r.credential && (strings.EqualFold(key, "password") || strings.HasSuffix(strings.ToUpper(key), "_TOKEN")) {
			return r
		}
	}
	return nil
}

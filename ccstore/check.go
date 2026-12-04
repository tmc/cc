//go:generate sh generate.sh b015b22246c8bac4cdfc6bbd9cf30bf7e5037f17

package ccstore

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Check reports whether data is one JSON object conforming to the published
// marker, metadata, trace, change, or envelope schema. It checks the fields
// of that object, including nested values, and rejects duplicate property names.
// It does not read referenced objects.
func Check(data []byte) error {
	v, err := decodeValue(data)
	if err != nil {
		return err
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return errors.New("expected a layout object")
	}
	tag, _ := obj["schema"].(string)
	doc, ok := schemaFiles[tag]
	if !ok {
		return errors.New("missing or unknown layout schema")
	}
	spec, err := schemas()
	if err != nil {
		return err
	}
	if spec[doc] == nil {
		return fmt.Errorf("missing embedded schema %q", doc)
	}
	return spec.check(doc, spec[doc], obj)
}

func checkRecord(data json.RawMessage) error {
	v, err := decodeValue(data)
	if err != nil {
		return err
	}
	spec, err := schemas()
	if err != nil {
		return err
	}
	const doc = "trace.schema.json"
	return spec.check(doc, &rule{Ref: "#/$defs/TraceRecord"}, v)
}

func decodeValue(data []byte) (any, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("invalid UTF-8 in JSON")
	}
	if !json.Valid(data) {
		return nil, errors.New("invalid JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return readValue(dec)
}

// Repeated names have different meanings to different JSON decoders. In
// particular, unmarshaling into Go structs may merge repeated objects.
func readValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		obj := make(map[string]any)
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, err
			}
			name := key.(string) // json.Valid already checked the syntax.
			if _, ok := obj[name]; ok {
				return nil, fmt.Errorf("duplicate property %q", name)
			}
			obj[name], err = readValue(dec)
			if err != nil {
				return nil, err
			}
		}
		_, err = dec.Token()
		return obj, err
	case json.Delim('['):
		var values []any
		for dec.More() {
			x, err := readValue(dec)
			if err != nil {
				return nil, err
			}
			values = append(values, x)
		}
		_, err = dec.Token()
		return values, err
	default:
		return tok, nil
	}
}

var schemaFiles = map[string]string{
	"seshi/layout/1":   "layout.schema.json",
	"seshi/layout/2":   "layout.schema.json",
	"seshi/change/1":   "change.schema.json",
	"seshi/envelope/1": "envelope.schema.json",
	"seshi/metadata/1": "metadata.schema.json",
	"seshi/trace/1":    "trace.schema.json",
}

// Interpret just the vocabulary used by the pinned schemas. The fields and
// their constraints come from the vendored files, including which objects
// accept extension fields (for example, trace.metadata).
//
//go:embed schemas/*.schema.json
var schemaFS embed.FS

type documents map[string]*rule

var schemas = sync.OnceValues(func() (documents, error) {
	files, err := fs.Glob(schemaFS, "schemas/*.schema.json")
	if err != nil {
		return nil, err
	}
	docs := make(documents)
	for _, file := range files {
		data, err := schemaFS.ReadFile(file)
		if err != nil {
			return nil, err
		}
		var r rule
		if err := json.Unmarshal(data, &r); err != nil {
			return nil, fmt.Errorf("load %s: %w", file, err)
		}
		docs[path.Base(file)] = &r
	}
	return docs, nil
})

type rule struct {
	Ref           string           `json:"$ref"`
	Defs          map[string]*rule `json:"$defs"`
	Type          typeList
	Const         any
	Enum          []string
	OneOf         []*rule
	Pattern       *regexp.Regexp
	Format        string
	MinLength     int
	MaxLength     int
	Minimum       *int
	MinItems      int
	MaxItems      int
	Items         *rule
	Properties    map[string]*rule
	Required      []string
	Additional    *rule `json:"additionalProperties"`
	PropertyNames *rule
	MaxProperties int
	deny          bool
}

// A boolean schema accepts or rejects every value.
func (r *rule) UnmarshalJSON(data []byte) error {
	switch string(data) {
	case "false":
		r.deny = true
		return nil
	case "true":
		return nil
	}
	type plain rule
	decl := struct {
		*plain
		ID          string `json:"$id"`
		Schema      string `json:"$schema"`
		Title       string
		Description string
	}{plain: (*plain)(r)}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(&decl)
}

type typeList []string

func (list *typeList) UnmarshalJSON(data []byte) error {
	if data[0] == '[' {
		return json.Unmarshal(data, (*[]string)(list))
	}
	var t string
	if err := json.Unmarshal(data, &t); err != nil {
		return err
	}
	*list = []string{t}
	return nil
}

func (d documents) check(doc string, r *rule, v any) error {
	if r == nil { // No constraint on the value.
		return nil
	}
	if r.deny {
		return errors.New("unknown property")
	}
	if r.Ref != "" {
		file, name, ok := strings.Cut(r.Ref, "#/$defs/")
		if file != "" {
			doc = file
		}
		if !ok || d[doc] == nil || d[doc].Defs[name] == nil {
			return fmt.Errorf("invalid schema reference %q", r.Ref)
		}
		return d.check(doc, d[doc].Defs[name], v)
	}
	if r.OneOf != nil {
		n := 0
		for _, alt := range r.OneOf {
			if d.check(doc, alt, v) == nil {
				n++
			}
		}
		if n != 1 {
			return errors.New("value must match exactly one schema variant")
		}
	}
	if r.Const != nil && r.Const != v {
		return fmt.Errorf("expected %v", r.Const)
	}
	if r.Enum != nil {
		s, ok := v.(string)
		if !ok || !slices.Contains(r.Enum, s) {
			return fmt.Errorf("expected one of %v", r.Enum)
		}
	}

	var kind string
	switch v := v.(type) {
	case nil:
		kind = "null"
	case bool:
		kind = "boolean"
	case string:
		kind = "string"
		n := utf8.RuneCountInString(v)
		if n < r.MinLength || r.MaxLength > 0 && n > r.MaxLength {
			return errors.New("invalid string length")
		}
		if r.Pattern != nil && !r.Pattern.MatchString(v) {
			return fmt.Errorf("expected string matching %s", r.Pattern)
		}
		if r.Format == "date-time" && !validDateTime(v) {
			return errors.New("expected RFC 3339 date-time")
		}
	case json.Number:
		kind = "number"
		integer, sign := numberProperties(string(v))
		if integer && slices.Contains(r.Type, "integer") {
			kind = "integer"
		}
		// All minima in the pinned schemas are 0, or 1 for a whole count.
		if r.Minimum != nil && (sign < 0 || *r.Minimum == 1 && sign == 0) {
			return fmt.Errorf("expected a number >= %d", *r.Minimum)
		}
	case []any:
		kind = "array"
		if len(v) < r.MinItems || r.MaxItems > 0 && len(v) > r.MaxItems {
			return errors.New("invalid array length")
		}
		for i, x := range v {
			if err := d.check(doc, r.Items, x); err != nil {
				return fmt.Errorf("[%d]: %w", i, err)
			}
		}
	case map[string]any:
		kind = "object"
		if r.MaxProperties > 0 && len(v) > r.MaxProperties {
			return errors.New("too many properties")
		}
		for _, k := range r.Required {
			if _, ok := v[k]; !ok {
				return fmt.Errorf("missing %q", k)
			}
		}
		for k, x := range v {
			if err := d.check(doc, r.PropertyNames, k); err != nil {
				return fmt.Errorf("property name %q: %w", k, err)
			}
			prop := r.Properties[k]
			if prop == nil {
				prop = r.Additional
			}
			if err := d.check(doc, prop, x); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		}
	}
	if len(r.Type) != 0 && !slices.Contains(r.Type, kind) {
		return fmt.Errorf("expected %s, got %s", strings.Join(r.Type, " or "), kind)
	}
	return nil
}

// time.Parse alone accepts a one-digit hour, a comma before the fraction,
// and out-of-range zone offsets. Check the wire spelling first.
var dateTime = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}[Tt ][0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?([Zz]|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

func validDateTime(s string) bool {
	if !dateTime.MatchString(s) {
		return false
	}
	s = s[:10] + "T" + strings.ToUpper(s[11:])
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

// numberProperties classifies an already parsed JSON number without rounding
// large counts or expanding an exponent such as 1e99999999999.
func numberProperties(s string) (integer bool, sign int) {
	sign = 1
	if s[0] == '-' {
		sign = -1
		s = s[1:]
	}
	exp := 0
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		exp, _ = strconv.Atoi(s[i+1:]) // Out-of-range exponents saturate.
		s = s[:i]
	}
	whole, frac, _ := strings.Cut(s, ".")
	digits := whole + frac
	nonzero := strings.TrimRight(digits, "0")
	if nonzero == "" {
		return true, 0
	}
	return exp >= len(nonzero)-len(whole), sign
}

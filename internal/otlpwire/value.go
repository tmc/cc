package otlpwire

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

// A KeyValue is an OTLP attribute.
type KeyValue struct {
	Key   string   `json:"key"`
	Value AnyValue `json:"value"`
}

// Attr makes an attribute from a JSON-compatible value. Byte slices represent
// bytes and maps use sorted keys. Unsupported values fail during JSON encoding.
func Attr(key string, value any) KeyValue {
	w, err := makeValue(value, 0)
	return KeyValue{key, AnyValue{w, err}}
}

// AnyValue is an OTLP scalar, array or key-value list. Its zero value is unset.
type AnyValue struct {
	wire value
	err  error
}

// Value returns a string, int64, float64, bool, []byte, []any, map[string]any,
// or nil for an unset value.
func (v AnyValue) Value() any { return v.wire.native() }

func (v AnyValue) MarshalJSON() ([]byte, error) {
	if v.err != nil {
		return nil, v.err
	}
	return json.Marshal(v.wire)
}

func (v *AnyValue) UnmarshalJSON(b []byte) error {
	var w value
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	if err := w.check(); err != nil {
		return err
	}
	*v = AnyValue{wire: w}
	return nil
}

// Use pointers so zero, false, and empty strings retain their type. Keeping
// this tree separate from AnyValue lets encoding/json walk it in one pass.
type value struct {
	String *string       `json:"stringValue,omitempty"`
	Bool   *bool         `json:"boolValue,omitempty"`
	Int    *intValue     `json:"intValue,omitempty"`
	Double *doubleValue  `json:"doubleValue,omitempty"`
	Bytes  *bytesValue   `json:"bytesValue,omitempty"`
	Array  *list[value]  `json:"arrayValue,omitempty"`
	Object *list[member] `json:"kvlistValue,omitempty"`
}

type list[T any] struct {
	Values []T `json:"values,omitempty"`
}

type member struct {
	Key   string `json:"key"`
	Value value  `json:"value"`
}

// ProtoJSON accepts both base64 alphabets with or without padding. The
// default encoding/json marshaler writes standard padded base64.
type bytesValue []byte

func (v *bytesValue) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	enc := base64.StdEncoding
	if strings.ContainsAny(s, "-_") {
		enc = base64.URLEncoding
	}
	if !strings.HasSuffix(s, "=") {
		enc = enc.WithPadding(base64.NoPadding)
	}
	data, err := enc.DecodeString(s)
	if err == nil {
		*v = data
	}
	return err
}

type intValue int64
type doubleValue float64

func (v intValue) MarshalJSON() ([]byte, error) {
	return []byte(strconv.Quote(strconv.FormatInt(int64(v), 10))), nil
}

func (v *intValue) UnmarshalJSON(b []byte) error {
	n, err := strconv.ParseInt(integerText(b), 10, 64)
	if err == nil {
		*v = intValue(n)
	}
	return err
}

func (v doubleValue) MarshalJSON() ([]byte, error) {
	f := float64(v)
	switch {
	case math.IsNaN(f):
		return []byte(`"NaN"`), nil
	case math.IsInf(f, 1):
		return []byte(`"Infinity"`), nil
	case math.IsInf(f, -1):
		return []byte(`"-Infinity"`), nil
	}
	return json.Marshal(f)
}

func (v *doubleValue) UnmarshalJSON(b []byte) error {
	f, err := strconv.ParseFloat(numberText(b), 64)
	if err == nil {
		*v = doubleValue(f)
	}
	return err
}

func makeValue(x any, depth int) (value, error) {
	if depth > 256 {
		return value{}, fmt.Errorf("attribute nesting exceeds 256")
	}
	switch x := x.(type) {
	case nil:
		return value{}, nil
	case string:
		return value{String: &x}, nil
	case bool:
		return value{Bool: &x}, nil
	case int:
		n := intValue(x)
		return value{Int: &n}, nil
	case int64:
		n := intValue(x)
		return value{Int: &n}, nil
	case float64:
		n := doubleValue(x)
		return value{Double: &n}, nil
	case json.Number:
		if !strings.ContainsAny(string(x), "eE.") {
			n, err := x.Int64()
			v := intValue(n)
			return value{Int: &v}, err
		}
		n, err := x.Float64()
		v := doubleValue(n)
		return value{Double: &v}, err
	case []byte:
		x = slices.Clone(x)
		if x == nil {
			x = []byte{}
		}
		b := bytesValue(x)
		return value{Bytes: &b}, nil
	case []string:
		items := make([]value, len(x))
		for i, s := range x {
			items[i] = value{String: &s}
		}
		return value{Array: &list[value]{items}}, nil
	case []any:
		items := make([]value, len(x))
		for i, elem := range x {
			v, err := makeValue(elem, depth+1)
			if err != nil {
				return value{}, err
			}
			items[i] = v
		}
		return value{Array: &list[value]{items}}, nil
	case map[string]any:
		fields := make([]member, 0, len(x))
		for _, k := range slices.Sorted(maps.Keys(x)) {
			v, err := makeValue(x[k], depth+1)
			if err != nil {
				return value{}, err
			}
			fields = append(fields, member{k, v})
		}
		return value{Object: &list[member]{fields}}, nil
	default:
		// RawMessage and typed structs/slices follow their Go JSON encoding.
		b, err := json.Marshal(x)
		if err != nil {
			return value{}, err
		}
		var elem any
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		if err := d.Decode(&elem); err != nil {
			return value{}, err
		}
		return makeValue(elem, depth+1)
	}
}

func (v value) check() error {
	n := 0
	for _, present := range [...]bool{v.String != nil, v.Bool != nil, v.Int != nil, v.Double != nil, v.Bytes != nil, v.Array != nil, v.Object != nil} {
		if present {
			n++
		}
	}
	if n > 1 {
		return fmt.Errorf("multiple alternatives in OTLP AnyValue")
	}
	if v.Array != nil {
		for _, elem := range v.Array.Values {
			if err := elem.check(); err != nil {
				return err
			}
		}
	}
	if v.Object != nil {
		for _, m := range v.Object.Values {
			if err := m.Value.check(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (v value) native() any {
	switch {
	case v.String != nil:
		return *v.String
	case v.Bool != nil:
		return *v.Bool
	case v.Int != nil:
		return int64(*v.Int)
	case v.Double != nil:
		return float64(*v.Double)
	case v.Bytes != nil:
		return slices.Clone([]byte(*v.Bytes))
	case v.Array != nil:
		a := make([]any, len(v.Array.Values))
		for i, elem := range v.Array.Values {
			a[i] = elem.native()
		}
		return a
	case v.Object != nil:
		obj := make(map[string]any, len(v.Object.Values))
		for _, m := range v.Object.Values {
			obj[m.Key] = m.Value.native()
		}
		return obj
	}
	return nil
}

package otlpwire

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// A Request is an ExportTraceServiceRequest.
type Request struct {
	ResourceSpans []ResourceSpans `json:"resourceSpans,omitempty"`
}

// ResourceSpans groups the instrumentation scopes of a resource.
type ResourceSpans struct {
	Resource   Resource     `json:"resource"`
	ScopeSpans []ScopeSpans `json:"scopeSpans,omitempty"`
	SchemaURL  string       `json:"schemaUrl,omitempty"`
}

// A Resource describes the entity producing telemetry.
type Resource struct {
	Attributes             []KeyValue `json:"attributes,omitempty"`
	DroppedAttributesCount uint32     `json:"droppedAttributesCount,omitempty"`
}

// ScopeSpans groups the spans from one instrumentation scope.
type ScopeSpans struct {
	Scope     Scope  `json:"scope"`
	Spans     []Span `json:"spans,omitempty"`
	SchemaURL string `json:"schemaUrl,omitempty"`
}

// A Scope identifies the instrumentation reporting the spans.
type Scope struct {
	Name                   string     `json:"name,omitempty"`
	Version                string     `json:"version,omitempty"`
	Attributes             []KeyValue `json:"attributes,omitempty"`
	DroppedAttributesCount uint32     `json:"droppedAttributesCount,omitempty"`
}

// A Span describes an operation. IDs are hex strings, times are Unix nanoseconds
// and Kind is the numeric OTLP SpanKind.
type Span struct {
	TraceID                string     `json:"traceId"`
	SpanID                 string     `json:"spanId"`
	TraceState             string     `json:"traceState,omitempty"`
	ParentSpanID           string     `json:"parentSpanId,omitempty"`
	Name                   string     `json:"name"`
	Kind                   int        `json:"kind,omitempty"`
	StartTimeUnixNano      uint64     `json:"startTimeUnixNano,string"`
	EndTimeUnixNano        uint64     `json:"endTimeUnixNano,string"`
	Attributes             []KeyValue `json:"attributes,omitempty"`
	DroppedAttributesCount uint32     `json:"droppedAttributesCount,omitempty"`
	Events                 []Event    `json:"events,omitempty"`
	DroppedEventsCount     uint32     `json:"droppedEventsCount,omitempty"`
	Links                  []Link     `json:"links,omitempty"`
	DroppedLinksCount      uint32     `json:"droppedLinksCount,omitempty"`
	Status                 *Status    `json:"status,omitempty"`
	Flags                  uint32     `json:"flags,omitempty"`
}

// An Event records a named instant during a span.
type Event struct {
	TimeUnixNano           uint64     `json:"timeUnixNano,string"`
	Name                   string     `json:"name"`
	Attributes             []KeyValue `json:"attributes,omitempty"`
	DroppedAttributesCount uint32     `json:"droppedAttributesCount,omitempty"`
}

// A Link identifies another span related to this operation.
type Link struct {
	TraceID                string     `json:"traceId"`
	SpanID                 string     `json:"spanId"`
	TraceState             string     `json:"traceState,omitempty"`
	Attributes             []KeyValue `json:"attributes,omitempty"`
	DroppedAttributesCount uint32     `json:"droppedAttributesCount,omitempty"`
	Flags                  uint32     `json:"flags,omitempty"`
}

// Status records an OTLP status code (0 unset, 1 OK, 2 error).
type Status struct {
	Message string `json:"message,omitempty"`
	Code    int    `json:"code,omitempty"`
}

// A Response is an ExportTraceServiceResponse.
type Response struct {
	PartialSuccess *PartialSuccess `json:"partialSuccess,omitempty"`
}

// PartialSuccess reports rejected spans or a warning from the receiver.
type PartialSuccess struct {
	RejectedSpans int64  `json:"rejectedSpans,string,omitempty"`
	ErrorMessage  string `json:"errorMessage,omitempty"`
}

// MaxRequestBytes is the maximum OTLP/JSON request size accepted by DecodeRequest.
const MaxRequestBytes = 64 << 20

// DecodeRequest reads one OTLP/JSON request, ignoring unknown message fields.
func DecodeRequest(r io.Reader) (Request, error) {
	var req Request
	if err := decode(r, &req, MaxRequestBytes); err != nil {
		return Request{}, err
	}
	return req, nil
}

// UnmarshalTraces decodes one OTLP/JSON request or the single ResourceSpans
// object used in cc span streams. Each document is bounded as in DecodeRequest.
func UnmarshalTraces(b []byte) ([]ResourceSpans, error) {
	if len(b) > MaxRequestBytes {
		return nil, fmt.Errorf("OTLP document exceeds %d bytes", MaxRequestBytes)
	}
	var doc struct {
		Request
		Resource  *Resource    `json:"resource"`
		Scopes    []ScopeSpans `json:"scopeSpans"`
		SchemaURL string       `json:"schemaUrl"`
	}
	if err := unmarshal(b, &doc); err != nil {
		return nil, err
	}
	if doc.Scopes != nil || doc.Resource != nil {
		if doc.ResourceSpans != nil {
			return nil, fmt.Errorf("mixed request and resource spans")
		}
		rs := ResourceSpans{ScopeSpans: doc.Scopes, SchemaURL: doc.SchemaURL}
		if doc.Resource != nil {
			rs.Resource = *doc.Resource
		}
		return []ResourceSpans{rs}, nil
	}
	if doc.ResourceSpans == nil {
		// An empty request is valid. Other signals and unrelated JSON are not traces.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(b, &fields); err != nil || len(fields) != 0 {
			return nil, fmt.Errorf("expected OTLP trace request or resource spans")
		}
	}
	return doc.ResourceSpans, nil
}

// DecodeResponse reads one OTLP/JSON response of up to 4 MiB.
func DecodeResponse(r io.Reader) (Response, error) {
	var resp Response
	if err := decode(r, &resp, 4<<20); err != nil {
		return Response{}, err
	}
	return resp, nil
}

func decode(r io.Reader, v any, limit int64) error {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return err
	}
	if int64(len(b)) > limit {
		return fmt.Errorf("OTLP document exceeds %d bytes", limit)
	}
	return unmarshal(b, v)
}

func unmarshal(b []byte, v any) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		return fmt.Errorf("expected OTLP JSON object")
	}
	// A small document can still describe millions of empty structs. Bound
	// nesting and the number of fields and elements before allocating them.
	var depth, nodes int
	quoted := false
	for i := 0; i < len(b); i++ {
		if quoted && b[i] == '\\' {
			i++
			continue
		}
		if b[i] == '"' {
			quoted = !quoted
		} else if !quoted {
			switch b[i] {
			case '{', '[':
				depth++
				nodes++
			case '}', ']':
				depth--
			case ',':
				nodes++
			}
			if depth > 256 || nodes > 1<<20 {
				return fmt.Errorf("OTLP document too complex")
			}
		}
	}
	return json.Unmarshal(b, v)
}

// OTLP readers must accept either numbers or decimal strings for 64-bit fields.
type uintValue uint64

func (v *uintValue) UnmarshalJSON(b []byte) error {
	n, err := strconv.ParseUint(integerText(b), 10, 64)
	if err == nil {
		*v = uintValue(n)
	}
	return err
}

func numberText(b []byte) string {
	if len(b) >= 2 && b[0] == '"' && b[len(b)-1] == '"' {
		return string(b[1 : len(b)-1])
	}
	return string(b)
}

// integerText converts a fractional or exponential spelling to decimal without
// a float64 round-trip. On invalid input it returns the original spelling so
// the caller's ParseInt or ParseUint reports the error.
func integerText(b []byte) string {
	s := numberText(b)
	if !strings.ContainsAny(s, ".eE") || !json.Valid([]byte(s)) {
		return s
	}
	mantissa := s
	var shift int64
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		var err error
		shift, err = strconv.ParseInt(s[i+1:], 10, 32)
		if err != nil {
			return s
		}
		mantissa = s[:i]
	}
	mantissa, neg := strings.CutPrefix(mantissa, "-")
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return "0"
	}
	shift -= int64(len(fraction))
	end := int64(len(digits)) + shift
	if end < 1 || end > 20 {
		return s
	}
	if shift < 0 {
		if strings.Trim(digits[end:], "0") != "" {
			return s
		}
		digits = digits[:end]
	} else {
		digits += strings.Repeat("0", int(shift))
	}
	if neg {
		return "-" + digits
	}
	return digits
}

func (s *Span) UnmarshalJSON(b []byte) error {
	type plain Span
	err := json.Unmarshal(b, &struct {
		*plain
		Start *uintValue `json:"startTimeUnixNano"`
		End   *uintValue `json:"endTimeUnixNano"`
	}{(*plain)(s), (*uintValue)(&s.StartTimeUnixNano), (*uintValue)(&s.EndTimeUnixNano)})
	if err != nil {
		return err
	}
	if !validID(s.TraceID, 16) || !validID(s.SpanID, 8) || (s.ParentSpanID != "" && !validID(s.ParentSpanID, 8)) {
		return fmt.Errorf("invalid OTLP span ID or trace ID")
	}
	for _, l := range s.Links {
		if !validID(l.TraceID, 16) || !validID(l.SpanID, 8) {
			return fmt.Errorf("invalid OTLP link ID")
		}
	}
	return nil
}

func validID(id string, size int) bool {
	if len(id) != 2*size || strings.Trim(id, "0") == "" {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (e *Event) UnmarshalJSON(b []byte) error {
	type plain Event
	return json.Unmarshal(b, &struct {
		*plain
		Time *uintValue `json:"timeUnixNano"`
	}{(*plain)(e), (*uintValue)(&e.TimeUnixNano)})
}

func (p *PartialSuccess) UnmarshalJSON(b []byte) error {
	type plain PartialSuccess
	return json.Unmarshal(b, &struct {
		*plain
		Rejected *intValue `json:"rejectedSpans"`
	}{(*plain)(p), (*intValue)(&p.RejectedSpans)})
}

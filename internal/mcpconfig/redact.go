// Package mcpconfig redacts values in MCP configuration documents.
package mcpconfig

import "regexp"

var secretKey = regexp.MustCompile(`(?i)token|secret|key|passw|auth|credential|cookie`)

// Redact replaces secret-bearing values in a decoded JSON value.
func Redact(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			switch {
			case k == "environment" || k == "env" || k == "headers" || k == "http_headers":
				if m, ok := x.(map[string]any); ok {
					r := make(map[string]any, len(m))
					for mk := range m {
						r[mk] = "REDACTED"
					}
					out[k] = r
				} else {
					out[k] = "REDACTED"
				}
			case secretKey.MatchString(k):
				if _, ok := x.(string); ok {
					out[k] = "REDACTED"
					continue
				}
				out[k] = Redact(x)
			default:
				out[k] = Redact(x)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = Redact(x)
		}
		return out
	}
	return v
}

// Sensitive reports whether a field name suggests a credential.
func Sensitive(key string) bool { return secretKey.MatchString(key) }

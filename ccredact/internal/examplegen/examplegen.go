// Package examplegen expands synthetic secrets in redaction examples.
package examplegen

import (
	"encoding/base64"
	"errors"
	"math/rand/v2"
	"strings"
)

// Expand replaces each {{gen:kind}} placeholder with a fresh example value.
// It returns an error for an unknown kind or an unfinished placeholder.
func Expand(s string) (string, error) {
	const prefix = "{{gen:"
	var out strings.Builder
	for {
		before, after, ok := strings.Cut(s, prefix)
		out.WriteString(before)
		if !ok {
			return out.String(), nil
		}
		kind, rest, ok := strings.Cut(after, "}}")
		if !ok {
			return "", errors.New("unterminated generator placeholder")
		}
		v, err := generate(kind)
		if err != nil {
			return "", err
		}
		out.WriteString(v)
		s = rest
	}
}

func generate(kind string) (string, error) {
	switch kind {
	case "alnum32", "opaque":
		return alnum(32), nil
	case "alnum36":
		return alnum(36), nil
	case "upper16":
		return strings.ToUpper(alnum(16)), nil
	case "private-key":
		return "-----BEGIN PRIVATE KEY-----\n" + alnum(32) + "\n-----END PRIVATE KEY-----", nil
	case "openai-project-key":
		return "sk-proj-" + alnum(32), nil
	case "anthropic-key":
		return "sk-ant-" + alnum(32), nil
	case "openai-key":
		return "sk-" + alnum(32), nil
	case "aws-key":
		return "AKIA" + strings.ToUpper(alnum(16)), nil
	case "github-token":
		return "ghp_" + alnum(36), nil
	case "google-key":
		return "AIza" + alnum(35), nil
	case "slack-token":
		return "xoxb-" + alnum(32), nil
	case "stripe-key":
		return "sk_live_" + alnum(32), nil
	case "jwt":
		enc := base64.RawURLEncoding.EncodeToString
		return enc([]byte(`{"alg":"HS256"}`)) + "." +
			enc([]byte(`{"sub":"`+alnum(32)+`"}`)) + "." + alnum(32), nil
	case "email":
		return alnum(32) + "@example.invalid", nil
	default:
		return "", errors.New("unknown generator kind")
	}
}

func alnum(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[rand.IntN(len(alphabet))]
	}
	return string(b)
}

package ccredact

import "regexp"

// Rules is an ordered set of compiled redaction rules. Its zero value is
// empty. A rule set can be shared by concurrent redactors.
type Rules struct {
	list []rule
}

type rule struct {
	id         string
	re         *regexp.Regexp
	repl       string
	auth       bool // also redact raw and structured Authorization headers
	credential bool // also redact JSON credential fields
}

// Builtin returns the shared rules for private keys, API keys, authorization
// headers, Stripe keys, JWTs, URL credentials, assignments, and email.
func Builtin() *Rules {
	return &builtin
}

func textRule(id, pattern, repl string) rule {
	return rule{id: id, re: regexp.MustCompile(pattern), repl: repl}
}

var builtin = Rules{list: []rule{
	textRule("private-key", `(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`, "[REDACTED_PRIVATE_KEY]"),
	textRule("openai-project-key", `sk-proj-[A-Za-z0-9_-]{20,}`, "[REDACTED_API_KEY]"),
	textRule("anthropic-key", `sk-ant-[A-Za-z0-9_-]{20,}`, "[REDACTED_API_KEY]"),
	textRule("openai-key", `sk-[A-Za-z0-9]{20,}`, "[REDACTED_API_KEY]"),
	textRule("aws-key", `AKIA[0-9A-Z]{16}`, "[REDACTED_AWS_KEY]"),
	textRule("github-token", `gh[pousr]_[A-Za-z0-9]{36,255}`, "[REDACTED_GITHUB_TOKEN]"),
	textRule("google-key", `AIza[0-9A-Za-z_-]{35}`, "[REDACTED_GOOGLE_KEY]"),
	textRule("slack-token", `xox[baprs]-[A-Za-z0-9-]{10,}`, "[REDACTED_SLACK_TOKEN]"),
	{
		id: "authorization", auth: true, repl: "[REDACTED_TOKEN]",
		re: regexp.MustCompile(`(?i)(?P<name>'[ \t]*authorization)[ \t]*[:=][^'\r\n]+` +
			`|(?P<name>"[ \t]*authorization)[ \t]*[:=](?:\\(?:\r?\n|[^\r\n])|[^"\\\r\n]|\\)+` +
			`|(?P<name>\bauthorization)[ \t]*[:=][ \t]*(?:` + quotedValue + `|[^\r\n]+)` +
			`|(?P<name>\bauthorization)[ \t]+(?:(?:bearer|basic)[ \t]+)?` + tokenValue +
			`|(?P<name>\bbearer)[ \t:=]+` + tokenValue),
	},
	textRule("stripe-key", `\b[psr]k_(?:test|live)_(?P<secret>[A-Za-z0-9_]+(?:\.\.\.)?)`, "XXXXX..."),
	textRule("jwt", `\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`, "[redacted:jwt]"),
	textRule("url-credentials", `[A-Za-z][A-Za-z0-9+.-]*://(?P<secret>[^/@?#\s:]+:[^/@?#\s]*)@`, "[redacted:url-credentials]"),
	{
		id: "credential-assignment", credential: true, repl: "[redacted:credential-assignment]",
		re: regexp.MustCompile(`(?i)\b(?:[A-Z_][A-Z0-9_]*_TOKEN|password)["']?[ \t]*[:=][ \t]*(?:"(?P<secret>` + jsonChar + `+)"|'(?P<secret>[^'\r\n]+)'|(?P<secret>[^\s'"]+))`),
	},
	textRule("email", `[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`, "[REDACTED_EMAIL]"),
}}

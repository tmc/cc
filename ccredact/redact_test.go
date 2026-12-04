package ccredact

import (
	"encoding/json"
	"testing"
)

func TestRedactAuthorization(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{"authorization bearer", "Authorization: Bearer x", "Authorization [REDACTED_TOKEN]"},
		{"authorization basic", "authorization: basic x", "authorization [REDACTED_TOKEN]"},
		{"bare bearer", "Bearer x", "Bearer [REDACTED_TOKEN]"},
		{"bare authorization", "Authorization: x", "Authorization [REDACTED_TOKEN]"},
		{"json header", `{"Authorization":"Bearer x","next":"unchanged"}`, `{"Authorization":"[REDACTED_TOKEN]","next":"unchanged"}`},
		{"json digest", `"AUTHORIZATION": "Digest username=\"u\", response=\"secret\""`, `"AUTHORIZATION": "[REDACTED_TOKEN]"`},
		{"raw digest", "Authorization: Digest username=\"u\", response=\"secret\"\r\nNext: unchanged", "Authorization [REDACTED_TOKEN]\r\nNext: unchanged"},
		{"shell argument", `curl -H 'Authorization: Token x' 'url'`, `curl -H 'Authorization [REDACTED_TOKEN]' 'url'`},
		{"double quoted argument", `curl -H "Authorization: Digest username=\"u\", response=\"secret\"" "url"`, `curl -H "Authorization [REDACTED_TOKEN]" "url"`},
		{"quoted bearer", `Bearer "x" in use`, "Bearer [REDACTED_TOKEN] in use"},
		{"single quoted bearer", `Bearer 'x' in use`, "Bearer [REDACTED_TOKEN] in use"},
		{"quoted credential", `Authorization Bearer "x" next`, "Authorization [REDACTED_TOKEN] next"},
		{"quoted assignment", `Authorization="Bearer x" next=keep`, "Authorization [REDACTED_TOKEN] next=keep"},
		{"leading space", `curl -H ' Authorization: Bearer x' next`, `curl -H ' Authorization [REDACTED_TOKEN]' next`},
		{"json header array", `{"Authorization":["Basic abc123secret"],"next":"keep"}`, `{"Authorization":["[REDACTED_TOKEN]"],"next":"keep"}`},
		{"authorization in prose", "Authorization handling in use", "Authorization [REDACTED_TOKEN] in use"},
		{"bearer in prose", "Bearer x in use", "Bearer [REDACTED_TOKEN] in use"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, n := (Redactor{}).String(tt.input)
			if got != tt.want || n.Total() != 1 {
				t.Errorf("RedactString(%q) = %q, %d; want %q, 1", tt.input, got, n.Total(), tt.want)
			}
		})
	}
}

func TestRedactAuthorizationJSON(t *testing.T) {
	input := `{"headers":{"aUtHoRiZaTiOn":"basic x","X-Other":"keep"},"more":{"Authorization":["opaque"]}}`
	want := `{"headers":{"X-Other":"keep","aUtHoRiZaTiOn":"[REDACTED_TOKEN]"},"more":{"Authorization":["[REDACTED_TOKEN]"]}}`
	got, n := (Redactor{}).JSON(json.RawMessage(input))
	if string(got) != want || n.Total() != 2 {
		t.Errorf("RedactJSON(%s) = %s, %d; want %s, 2", input, got, n.Total(), want)
	}
}

func TestJSONNumbers(t *testing.T) {
	raw := json.RawMessage(`{"a":9007199254740993,"b":1e1000,"c":"alice@example.com"}`)
	want := `{"a":9007199254740993,"b":1e1000,"c":"[REDACTED_EMAIL]"}`
	out, c := (Redactor{}).JSON(raw)
	if string(out) != want || c["email"] != 1 {
		t.Errorf("JSON = %s, %v; want %s, one email", out, c, want)
	}
}

func TestQuotedSecretDelimiters(t *testing.T) {
	tests := []struct{ input, want string }{
		{`API_TOKEN='space proof'; next=preserve`, `API_TOKEN='[redacted:credential-assignment]'; next=preserve`},
		{`password="a",value=keep`, `password="[redacted:credential-assignment]",value=keep`},
		{`Bearer "a", next`, `Bearer "[REDACTED_TOKEN]", next`},
	}
	x := Redactor{}
	for _, tt := range tests {
		s, c := x.String(tt.input)
		if s != tt.want || c.Total() != 1 {
			t.Errorf("String(%q) = %q, %v; want %q, one change", tt.input, s, c, tt.want)
		}
		if again, c := x.String(s); again != s || c.Total() != 0 {
			t.Errorf("String(%q) = %q, %v on second pass", s, again, c)
		}
	}
}

func TestInjectedWindowsHome(t *testing.T) {
	x := Redactor{Home: `C:\Users\example\`}
	got, c := x.String(`open C:\Users\example\logs`)
	if got != `open ~\logs` || c["home"] != 1 {
		t.Errorf("String = %q, %v", got, c)
	}
}

func TestQuotedCredentialFieldInText(t *testing.T) {
	got, c := (Redactor{}).String(`curl -d '{"password":"opaque text"}'`)
	want := `curl -d '{"password":"[redacted:credential-assignment]"}'`
	if got != want || c["credential-assignment"] != 1 {
		t.Errorf("String = %q, %v; want %q, one change", got, c, want)
	}
}

func TestContinuedAuthorization(t *testing.T) {
	x := Redactor{}
	for _, suffix := range []string{"\\", "\\\nrest\"", "\\\r\nrest\""} {
		in := `curl -H "Authorization: abc` + suffix
		got, hits := x.String(in)
		want := `curl -H "Authorization [REDACTED_TOKEN]`
		if suffix != "\\" {
			want += `"`
		}
		if got != want || hits.Total() != 1 {
			t.Errorf("String(%q) = %q, %v; want %q, one change", in, got, hits, want)
		}
		if again, hits := x.String(got); again != got || hits.Total() != 0 {
			t.Errorf("String(%q) = %q, %v on second pass", got, again, hits)
		}
	}
}

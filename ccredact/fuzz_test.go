package ccredact

import (
	"bytes"
	"encoding/json"
	"testing"
)

func FuzzRedactJSON(f *testing.F) {
	for _, seed := range []string{
		`{"Authorization":["Basic opaque",""],"request_id":9007199254740993}`,
		`{"headers":{"\u0041uthorization":"token"},"path":"/home/redact-test/src"}`,
		`["Bearer opaque",null,true,-1,1e400,{"command":"gh auth token"}]`,
		`"Authorization: Bearer [REDACTED_TOKEN]"`,
		`"Bearer \"\"00"`,
		`"password: \"quoted\""`,
		`"password:\"\"00000"`,
		`{"file":"sk-learn","text":"\\["}`,
	} {
		f.Add([]byte(seed))
	}
	x := Redactor{Home: corpusHome}
	f.Fuzz(func(t *testing.T, raw []byte) {
		if !json.Valid(raw) {
			// Mutations of the seed's text can still exercise the string
			// redactor even when they no longer form a JSON document.
			var err error
			raw, err = json.Marshal(string(raw))
			if err != nil {
				t.Fatal(err)
			}
		}
		out, _ := x.JSON(raw)
		if !json.Valid(out) {
			t.Fatalf("invalid JSON output %q", out)
		}
		again, hits := x.JSON(out)
		if hits.Total() != 0 || !bytes.Equal(out, again) {
			t.Fatalf("second pass changed %q to %q (%v hits)", out, again, hits)
		}
	})
}

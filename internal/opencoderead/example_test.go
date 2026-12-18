package opencoderead_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/tmc/cc/internal/opencoderead"
)

func Example() {
	s, err := opencoderead.ReadSession(context.Background(), "../../testdata/opencode-v2.json")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(s.Title, len(s.Messages))
	// Output:
	// An example 8
}

func ExampleSession_Entries() {
	s := opencoderead.Session{ID: "ses_example"}
	fmt.Println(s.Entries()[0].SessionID)
	// Output: ses_example
}
func ExampleSession() {
	s := opencoderead.Session{ID: "ses_example", Directory: "/work"}
	fmt.Println(s.ID, s.Directory)
	// Output:
	// ses_example /work
}

func ExamplePart() {
	p := opencoderead.Part{Type: "text", Text: "Hello"}
	fmt.Println(p.Type, p.Text)
	// Output:
	// text Hello
}

func ExampleMessage() {
	m := opencoderead.Message{Role: "assistant", ModelID: "alpha"}
	fmt.Println(m.Role, m.ModelID)
	// Output:
	// assistant alpha
}

func ExampleReadSession() {
	s, err := opencoderead.ReadSession(context.Background(), "../../testdata/opencode-v2.json")
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, m := range s.Messages {
		if m.Role == "assistant" {
			fmt.Println(m.ModelID, m.CompletionTokens)
		}
	}
	// Output:
	// alpha 13
	// alpha 14
	// beta 15
}

func ExampleReadFile() {
	es, err := opencoderead.ReadFile(context.Background(), "../../testdata/opencode-v1.json")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(es[0].SessionID, es[1].CustomTitle)
	// Output:
	// ses_v1 Read sample
}

func ExampleIsSessionPath() {
	fmt.Println(opencoderead.IsSessionPath("storage/session/local/ses_example.json"))
	// Output:
	// true
}

func ExampleDatabasePath() {
	fmt.Println(opencoderead.DatabasePath("opencode.db#ses_example"))
	// Output:
	// opencode.db ses_example true
}

func ExampleDatabaseSessions() {
	dir, err := os.MkdirTemp("", "opencode")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "opencode.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE session_v2(id TEXT, time_updated INTEGER);
		INSERT INTO session_v2 VALUES('ses_example',1000)`); err != nil {
		fmt.Println(err)
		return
	}
	sessions, err := opencoderead.DatabaseSessions(context.Background(), path)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, s := range sessions {
		fmt.Println(s.ID)
	}
	// Output:
	// ses_example
}

func ExampleDiscover() {
	sessions, err := opencoderead.Discover(context.Background(), "../../testdata/opencode-v2.json", time.Time{})
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, s := range sessions {
		fmt.Println(s.ID, s.SourcePath)
	}
	// Output:
	// ses_v2 ../../testdata/opencode-v2.json
}

func ExampleReadExport() {
	data := []byte(`{"info":{"id":"ses_demo","title":"Hello"},"messages":[]}`)
	es, err := opencoderead.ReadExport(context.Background(), data)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(es[1].CustomTitle)
	// Output:
	// Hello
}

func ExampleWriteExport() {
	es, err := opencoderead.ReadFile(context.Background(), "../../testdata/opencode-v2.json")
	if err != nil {
		fmt.Println(err)
		return
	}
	var buf bytes.Buffer
	if err := opencoderead.WriteExport(&buf, es); err != nil {
		fmt.Println(err)
		return
	}
	out, err := opencoderead.ReadExport(context.Background(), buf.Bytes())
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(out[0].SessionID, len(out))
	// Output:
	// ses_v2 10
}

func ExampleDecodeEvent() {
	raw := []byte(`{"type":"text","timestamp":1000,"sessionID":"ses_demo","part":{"id":"prt_1","type":"text","text":"Hello"}}`)
	e, ok := opencoderead.DecodeEvent(raw)
	fmt.Println(ok, e.Message.TextContent())
	// Output:
	// true Hello
}

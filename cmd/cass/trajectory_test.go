package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/cass/service"
)

func TestTrajectoryCommand(t *testing.T) {
	t.Setenv("CC_INDEX_REDACT", "false")
	const session = "0198a6c4-0000-7000-8000-00000000beef"
	body := func(msgs string) string {
		return `{"messages":[` + msgs + `],"metadata":{"user_id":"user_x_account_0198a6c4-0000-7000-8000-000000000001_session_` + session + `"},"model":"claude-test-1","system":"be brief"}`
	}
	before := `{"content":"hello","role":"user"},{"content":"hi","role":"assistant"},{"content":"what next","role":"user"}`
	after := `{"content":"Summary: greeted.","role":"user"},{"content":"what next","role":"user"}`
	dir := t.TempDir()
	capture := filepath.Join(dir, "proxy-traffic.1.jsonl")
	var lines bytes.Buffer
	for i, req := range []string{body(before), body(after)} {
		b, _ := json.Marshal(map[string]any{
			"timestamp":        time.Date(2026, 12, 7, 10, 0, i, 0, time.UTC),
			"url":              "https://api.anthropic.com/v1/messages",
			"status_code":      200,
			"response_headers": map[string][]string{"request-id": {"req_" + string(rune('a'+i))}},
			"request_body":     req,
		})
		lines.Write(append(b, '\n'))
	}
	if err := os.WriteFile(capture, lines.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	svc, err := service.New(service.Config{DBPath: filepath.Join(dir, "index.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	ctx := context.Background()
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := runTrajectory(ctx, svc, args, false, &out); err != nil {
			t.Fatalf("trajectory %v: %v", args, err)
		}
		return out.String()
	}
	if got := run("import", capture); got != "read 2 calls\n" {
		t.Errorf("import = %q", got)
	}
	if got := run("list", session); strings.Count(got, "claude-test-1") != 2 {
		t.Errorf("list:\n%s", got)
	}
	if got := run("show", "-body", session, "1"); got != body(before)+"\n" {
		t.Errorf("show -body = %s, want %s", got, body(before))
	}
	got := run("diff", session, "1", "2")
	for _, want := range []string{"2 removed, 1 added", "- ", "hello", "+ ", "Summary: greeted."} {
		if !strings.Contains(got, want) {
			t.Errorf("diff output lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "what next") {
		t.Errorf("diff lists an unchanged message:\n%s", got)
	}
	var out bytes.Buffer
	if err := runTrajectory(ctx, svc, []string{"show", session, "3"}, false, &out); err == nil {
		t.Error("show of a missing call succeeded")
	}
}

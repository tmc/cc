package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sandbox(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	dir := t.TempDir()
	t.Chdir(dir)
	return dir
}

func invoke(t *testing.T, code int, args ...string) []row {
	t.Helper()
	var out, stderr bytes.Buffer
	result := run(append([]string{args[0], "-json"}, args[1:]...), &out, &stderr)
	if result != code {
		t.Fatalf("%v: status %d, want %d: %s %s", args, result, code, &out, &stderr)
	}
	var rows []row
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestReviewedPlan(t *testing.T) {
	sandbox(t)
	invoke(t, 0, "add", "app", "--", "echo", "hi")
	plan := invoke(t, 0, "plan", "-harness", "pi,codex")[0].Plan
	if _, err := os.Stat(".codex/config.toml"); !os.IsNotExist(err) {
		t.Fatal("preview changed files")
	}
	invoke(t, 0, "apply", plan)
	invoke(t, 0, "check", "-harness", "codex,pi")
	invoke(t, 2, "apply", plan)
	invoke(t, 0, "rollback", plan)
	if _, err := os.Stat(".codex/config.toml"); !os.IsNotExist(err) {
		t.Fatal("rollback left generated file")
	}
	plan = invoke(t, 0, "plan", "-harness", "pi,codex")[0].Plan
	invoke(t, 0, "add", "other", "--", "echo")
	invoke(t, 2, "apply", plan)
	if _, err := os.Stat(".codex/config.toml"); !os.IsNotExist(err) {
		t.Fatal("stale plan changed files")
	}
}

func TestRecovery(t *testing.T) {
	sandbox(t)
	invoke(t, 0, "add", "app", "--", "echo")
	id := invoke(t, 0, "plan", "-harness", "codex,pi")[0].Plan
	plan, err := loadPlan(id)
	if err != nil {
		t.Fatal(err)
	}
	plan.Status = "applying"
	if err := plan.save(); err != nil {
		t.Fatal(err)
	}
	for _, c := range plan.Entries {
		if c.Write {
			if err := privateWrite(c.Path, c.After); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	invoke(t, 0, "apply", id)
	invoke(t, 0, "check", "-harness", "codex,pi")
	if err := os.WriteFile(".pi/mcp.json", []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, 2, "rollback", id)
	if _, err := os.Stat(".codex/config.toml"); err != nil {
		t.Fatal("partial rollback")
	}
}

func TestBudget(t *testing.T) {
	sandbox(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	invoke(t, 0, "add", "app", "-env", "CCMCP_TEST=stdio", "--", exe)
	invoke(t, 0, "probe", "app")
	if rows := invoke(t, 0, "tools", "app", "-search", "hell"); len(rows) != 1 || rows[0].Tools[0] != "hello" {
		t.Fatal(rows)
	}
	if rows := invoke(t, 0, "budget"); rows[0].Metrics["schema_tokens"].(float64) <= 0 {
		t.Fatal(rows)
	}
	if rows := invoke(t, 0, "bench", "app", "-n", "2"); len(rows) != 2 {
		t.Fatal(rows)
	}
	if rows := invoke(t, 0, "logs", "app"); len(rows) != 3 {
		t.Fatal(rows)
	}
}

func TestObserve(t *testing.T) {
	var out bytes.Buffer
	input := `{"hook_event_name":"PostToolUseFailure","tool_name":"mcp__demo__hello","tool_input":{"private":"secret"}}`
	if observe(strings.NewReader(input), &out, &out) != 0 || !strings.Contains(out.String(), "hello") || strings.Contains(out.String(), "secret") {
		t.Fatal(out.String())
	}
}

package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/internal/mcpprobe"
	"rsc.io/script"
	"rsc.io/script/scripttest"
)

func TestMain(m *testing.M) {
	switch os.Getenv("CCMCP_TEST") {
	case "cli":
		main()
	case "stdio":
		if err := testServer().Run(context.Background(), &mcp.StdioTransport{}); err != nil {
			os.Exit(1)
		}
	default:
		os.Exit(m.Run())
	}
}

func TestScript(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	scripttest.Test(t, t.Context(), script.NewEngine(), []string{"CCMCP_TEST=cli", "CCMCP=" + exe, "PATH=" + os.Getenv("PATH")}, "testdata/*.txtar")
}

func testServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "hello"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, struct{}, error) {
		return nil, struct{}{}, nil
	})
	return s
}

func TestProbe(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return testServer() }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test") != "value" {
			t.Error("missing header")
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	for _, s := range []server{
		{Command: exe, Env: map[string]string{"CCMCP_TEST": "stdio"}},
		{URL: srv.URL, Headers: map[string]string{"X-Test": "value"}},
	} {
		result, err := mcpprobe.Probe(s, 5*time.Second, t.TempDir())
		tools := result.Tools
		if err != nil || !slices.Equal(tools, []string{"hello"}) {
			t.Errorf("probe: %v %v", tools, err)
		}
	}
}

func TestGlobal(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	for _, k := range []string{"CODEX_HOME", "GEMINI_HOME", "ANTIGRAVITY_HOME", "CLAUDE_CONFIG_DIR", "PI_CODING_AGENT_DIR", "GROK_HOME", "NAC_HOME"} {
		t.Setenv(k, filepath.Join(home, k))
	}
	ts, err := targets(home, true)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, target := range ts {
		names = append(names, target.name)
		if !strings.HasPrefix(target.path, home+"/") {
			t.Fatal(target.path)
		}
	}
	for _, h := range ccpaths.Harnesses {
		if !slices.Contains(names, h) {
			t.Errorf("missing %s", h)
		}
	}
	for _, args := range [][]string{
		{"add", "-global", "a.b", "--", "echo", "mcp"},
		{"add", "-global", "web", "-url", "https://example.invalid/mcp"},
		{"sync", "-global", "-write"},
		{"check", "-global"},
	} {
		var buf bytes.Buffer
		if code := run(args, &buf, &buf); code != 0 {
			t.Fatalf("%v: %d: %s", args, code, &buf)
		}
	}
	for _, target := range ts {
		f, err := target.read()
		if err != nil {
			t.Fatal(err)
		}
		if len(f.servers) != 2 {
			t.Errorf("%s: %s", target.name, f.data)
		}
		if target.name == "nac" && !bytes.Contains(f.data, []byte("streamable_http")) {
			t.Error("missing NAC transport")
		}
		if target.name == "agy" && !bytes.Contains(f.data, []byte("serverUrl")) {
			t.Error("missing agy endpoint")
		}
	}
}

func TestInvalid(t *testing.T) {
	for _, s := range []string{`{"x":1,"x":2}`, `{"mcpServers":null}`, `{"mcpServers":{"x":1,"x":2}}`, `{"mcpServers":[}`} {
		if _, err := (target{name: "claude"}).parse([]byte(s)); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
}

func TestStale(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	f, err := (target{"codex", path}).read()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.set("x", object{"command": "hi"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# latest"), 0600); err != nil {
		t.Fatal(err)
	}
	if f.save() == nil {
		t.Fatal("replaced concurrently created file")
	}
}

func TestCatalog(t *testing.T) {
	for _, s := range []server{{Args: []string{"--token", "secret"}}, {Env: map[string]string{"X": "literal"}}, {URL: "https://host/?x=y"}, {Headers: map[string]string{"Authorization": "Bearer literal"}}} {
		if portable(s) {
			t.Errorf("allowed private field: %v", s)
		}
	}
}

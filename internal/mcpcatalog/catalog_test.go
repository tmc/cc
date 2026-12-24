package mcpcatalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRender(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := os.MkdirAll(Dir(), 0700); err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string]string{"profiles.toml": `[profiles.dev]
servers=["preview"]`, "catalog.json": `{"mcpServers":{"preview":{"command":"echo"},"private":{"command":"hidden"}}}`} {
		if err := os.WriteFile(filepath.Join(Dir(), file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	b, err := Render([]string{"@dev", "preview"})
	if err != nil || strings.Contains(string(b), "hidden") || !strings.Contains(string(b), "echo") {
		t.Fatalf("%s %v", b, err)
	}
	if _, err := Render([]string{"@missing"}); err == nil {
		t.Fatal("unknown profile accepted")
	}
}

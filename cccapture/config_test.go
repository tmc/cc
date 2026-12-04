package cccapture

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLookupExcludedAlias(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "configuration", ".claude")
	private := filepath.Join(base, "work", "private space")
	alias := filepath.Join(base, "work", "alias")
	for _, dir := range []string{home, private} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CLAUDE_HOME", home)
	if err := os.Symlink(private, alias); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "state.json")
	st, err := OpenState(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSession("demo", true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, exclude, cwd string
	}{
		{"excluded symlink", alias, private},
		{"working through symlink", private, alias},
		{"relative global exclusion", "../work/private space", alias},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := "[capture]\nenabled = true\nexclude = " + tc.exclude + "\n"
			if err := os.WriteFile(filepath.Join(home, "config"), []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := Lookup(path, "demo", tc.cwd)
			if err != nil || got != (Decision{false, "exclude"}) {
				t.Fatalf("Lookup = %+v, %v; want shared exclusion", got, err)
			}
		})
	}
}

package indexredact

import (
	"path/filepath"
	"testing"
)

func TestNew(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, tt := range []struct {
		value   string
		enabled bool
		wantErr bool
	}{
		{"", true, false},
		{"true", true, false},
		{"false", false, false},
		{"flase", false, true},
	} {
		t.Run("setting="+tt.value, func(t *testing.T) {
			t.Setenv("CC_INDEX_REDACT", tt.value)
			r, err := New()
			if (err != nil) != tt.wantErr || (r != nil) != tt.enabled {
				t.Fatalf("New() = %v, %v", r, err)
			}
			if r != nil {
				path, _ := r.String(filepath.Join(home, "project"))
				if want := filepath.Join("~", "project"); path != want {
					t.Errorf("redacted path = %q, want %q", path, want)
				}
			}
		})
	}
}

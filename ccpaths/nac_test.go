package ccpaths

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestNACHome(t *testing.T) {
	t.Setenv("NAC_HOME", "/custom/nac")
	t.Setenv("XDG_CONFIG_HOME", "/xdg")
	if got, err := NACHome(); err != nil || got != "/custom/nac" {
		t.Fatalf("home=%q,%v", got, err)
	}
	if got, err := DataHome("nac"); err != nil || got != "/custom/nac" {
		t.Fatalf("data home=%q,%v", got, err)
	}
	if got, err := SessionsRoot("nac"); err != nil || got != "/custom/nac" {
		t.Fatalf("root=%q,%v", got, err)
	}
	if _, err := ProjectDir("nac", "/repo"); err == nil {
		t.Fatal("project dir accepted")
	}
	if err := os.Unsetenv("NAC_HOME"); err != nil {
		t.Fatal(err)
	}
	if got, err := NACHome(); err != nil || got != "/xdg/nac" {
		t.Fatalf("xdg home=%q,%v", got, err)
	}
	t.Setenv("NAC_HOME", "relative")
	want, err := filepath.Abs("relative")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := NACHome(); err != nil || got != want {
		t.Fatalf("relative home=%q,%v", got, err)
	}
}

func ExampleNACHome() {
	previous, set := os.LookupEnv("NAC_HOME")
	os.Setenv("NAC_HOME", "/data/nac")
	defer func() {
		if set {
			os.Setenv("NAC_HOME", previous)
		} else {
			os.Unsetenv("NAC_HOME")
		}
	}()
	home, err := NACHome()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(filepath.Base(home))
	// Output: nac
}

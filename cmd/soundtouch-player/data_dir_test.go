package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPlayerDataDirectoryWithoutConfiguration(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	got, err := playerDataDirectory("")
	if err != nil || got != "" {
		t.Fatalf("playerDataDirectory(\"\") = %q, %v; want empty path and no error", got, err)
	}

	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	got, err = playerDataDirectory("")
	if err != nil || got != "" {
		t.Fatalf("playerDataDirectory(\"\") with XDG_CONFIG_HOME = %q, %v; want empty path and no error", got, err)
	}
}

func TestPlayerDataDirectoryWithConfiguration(t *testing.T) {
	t.Chdir(t.TempDir())
	base, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	want := filepath.Join(base, "separate-instance")
	for _, configured := range []string{want, "separate-instance"} {
		got, err := playerDataDirectory(configured)
		if err != nil || got != want {
			t.Errorf("playerDataDirectory(%q) = %q, %v; want %q and no error", configured, got, err, want)
		}
	}
}

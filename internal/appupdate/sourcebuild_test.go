package appupdate

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSourceUpdaterRequiresBetaChannel(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.json")
	u := NewSourceUpdater()
	if _, err := u.Start(cfg); err == nil || !strings.Contains(err.Error(), "Beta") {
		t.Fatalf("expected Beta channel guard, got %v", err)
	}
}

func TestDarwinBundleExtractionAndPlatformToolchains(t *testing.T) {
	if got := darwinAppBundleFromExecutable("/Users/dev/Applications/Cage.app/Contents/Resources/cage"); got != "/Users/dev/Applications/Cage.app" {
		t.Fatalf("bundle from Resources/cage = %q", got)
	}
	if got := darwinAppBundleFromExecutable("/Applications/Cage.app/Contents/MacOS/Cage"); got != "/Applications/Cage.app" {
		t.Fatalf("bundle from MacOS/Cage = %q", got)
	}
	if got := darwinAppBundleFromExecutable("/usr/local/bin/cage"); got != "" {
		t.Fatalf("non-bundle executable = %q", got)
	}
	for _, goos := range []string{"darwin", "linux", "windows"} {
		tools := requiredToolsForPlatform(goos)
		if len(tools) < 4 {
			t.Fatalf("%s missing required tools list: %v", goos, tools)
		}
	}
	missing := missingToolchain("darwin", []string{"PATH=/nonexistent-empty-dir"})
	if len(missing) != len(requiredToolsForPlatform("darwin")) {
		t.Fatalf("expected all tools missing on empty PATH, got %v", missing)
	}
}

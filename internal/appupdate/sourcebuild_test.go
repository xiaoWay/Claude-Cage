package appupdate

import (
	"os"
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
		if len(tools) < 7 {
			t.Fatalf("%s missing required tools list: %v", goos, tools)
		}
	}
	missing := missingToolchain("darwin", []string{"PATH=/nonexistent-empty-dir"})
	if len(missing) != len(requiredToolsForPlatform("darwin")) {
		t.Fatalf("expected all tools missing on empty PATH, got %v", missing)
	}
}

func TestCleanBuildIntermediatesPreservesGitAndUserProfile(t *testing.T) {
	profile := t.TempDir()
	userConfig := filepath.Join(profile, "config.json")
	if err := os.WriteFile(userConfig, []byte(`{"proxy_url":"socks5://127.0.0.1:17896"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(profile, "source-beta", "repo")
	for _, rel := range []string{".git/HEAD", "_output/bin/cage", "ui/node_modules/pkg/index.js", "ui/.generated/a.js", "internal/workbench/web/index.html"} {
		p := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cleanBuildIntermediates(repo)
	for _, removed := range []string{"_output", "ui/node_modules", "ui/.generated", "internal/workbench/web"} {
		if _, err := os.Stat(filepath.Join(repo, removed)); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed", removed)
		}
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "HEAD")); err != nil {
		t.Fatalf(".git should remain intact: %v", err)
	}
	if _, err := os.Stat(userConfig); err != nil {
		t.Fatalf("user config.json must never be touched: %v", err)
	}
}

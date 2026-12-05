package appupdate

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate/catalog"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

func TestAllowedURLAcceptsReleaseTagComparisonsAndRejectsInvalid(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, raw := range []string{
		"https://api.github.com/repos/" + repository + "/compare/v0.2.5..." + sha,
		"https://api.github.com/repos/" + repository + "/compare/v0.2.4...v0.2.5",
		"https://api.github.com/repos/" + repository + "/compare/v0.2.5...v0.2.6-beta.20261205.abc1234",
	} {
		u, _ := url.Parse(raw)
		if !allowedURL(u, false) {
			t.Fatalf("expected compare URL to be allowed: %s", raw)
		}
	}
	for _, raw := range []string{
		"https://api.github.com/repos/" + repository + "/compare/main..." + sha,
		"https://api.github.com/repos/" + repository + "/compare/v0.2.5...../../evil",
		"https://api.github.com/repos/" + repository + "/compare/v0.2...v0.2.5",
	} {
		u, _ := url.Parse(raw)
		if allowedURL(u, false) {
			t.Fatalf("expected invalid compare URL to be rejected: %s", raw)
		}
	}
}

func TestListRollbackTargetsForBetaMainAndStableBuilds(t *testing.T) {
	shaFloor := strings.Repeat("1", 40)
	shaMid1 := strings.Repeat("2", 40)
	shaMid2 := strings.Repeat("3", 40)
	shaCurr := strings.Repeat("4", 40)

	releasesJSON, _ := json.Marshal([]release{
		fixtureRelease("0.2.3", false),
		fixtureRelease("0.2.4", false),
		fixtureRelease("0.2.5-rc.1", true),
		fixtureRelease("0.2.5", false),
		fixtureRelease("0.2.6-beta.1", true),
		fixtureRelease("0.2.6-beta.2", true),
	})

	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		var body string
		switch {
		case strings.HasSuffix(r.URL.Path, "/releases"):
			body = string(releasesJSON)
		case strings.Contains(r.URL.Path, "/compare/v0.2.5..."+shaCurr):
			body = `{"status":"ahead","ahead_by":3,"base_commit":{"sha":"` + shaFloor + `"},"commits":[` +
				`{"sha":"` + shaMid1 + `","commit":{"message":"first fix\ndetails","committer":{"date":"2026-12-04T01:00:00Z"}}},` +
				`{"sha":"` + shaMid2 + `","commit":{"message":"second fix","committer":{"date":"2026-12-04T02:00:00Z"}}},` +
				`{"sha":"` + shaCurr + `","commit":{"message":"current head","committer":{"date":"2026-12-04T03:00:00Z"}}}` +
				`]}`
		case strings.Contains(r.URL.Path, "/compare/v0.2.5..."+shaFloor):
			body = `{"status":"identical","ahead_by":0,"base_commit":{"sha":"` + shaFloor + `"},"commits":[]}`
		case strings.Contains(r.URL.Path, "/compare/v0.2.4...v0.2.5"):
			body = `{"status":"ahead","ahead_by":1,"base_commit":{"sha":"` + shaMid1 + `"},"commits":[` +
				`{"sha":"` + shaMid2 + `","commit":{"message":"v0.2.5 prep","committer":{"date":"2026-12-03T10:00:00Z"}}}` +
				`]}`
		default:
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), ContentLength: -1, Request: r}, nil
	})}

	// 1. Beta prerelease build -> rolls back to intermediate beta.1, stable 0.2.5, and intermediate commits (excluding shaCurr).
	cat, _ := listRollbackTargets(context.Background(), client, version.Build{Version: "0.2.6-beta.2", Commit: shaCurr}, "darwin", "arm64")
	if cat.Error != "" || cat.FloorVersion != "0.2.5" {
		t.Fatalf("beta catalog = %+v", cat)
	}
	if len(cat.Releases) != 2 || cat.Releases[0].Version != "0.2.6-beta.1" || cat.Releases[1].Version != "0.2.5" || !cat.Releases[1].IsFloor {
		t.Fatalf("beta releases = %+v", cat.Releases)
	}
	if len(cat.Commits) != 2 || cat.Commits[0].Commit != shaMid2 || cat.Commits[1].Commit != shaMid1 {
		t.Fatalf("beta commits = %+v", cat.Commits)
	}

	// 2. main source build at 0.2.5 ahead of tag v0.2.5 -> floor is 0.2.5, includes 0.2.5 release + commits between v0.2.5 and shaCurr.
	cat, _ = listRollbackTargets(context.Background(), client, version.Build{Version: "0.2.5", Commit: shaCurr}, "darwin", "arm64")
	if cat.Error != "" || cat.FloorVersion != "0.2.5" {
		t.Fatalf("main-ahead catalog = %+v", cat)
	}
	if len(cat.Releases) != 1 || cat.Releases[0].Version != "0.2.5" {
		t.Fatalf("main-ahead releases = %+v", cat.Releases)
	}
	if len(cat.Commits) != 2 || cat.Commits[0].Commit != shaMid2 || cat.Commits[1].Commit != shaMid1 {
		t.Fatalf("main-ahead commits = %+v", cat.Commits)
	}

	// 3. Exact official stable 0.2.5 (commit == v0.2.5) -> floor shifts to previous stable 0.2.4 + intermediate 0.2.5-rc.1.
	cat, _ = listRollbackTargets(context.Background(), client, version.Build{Version: "0.2.5", Commit: shaFloor}, "darwin", "arm64")
	if cat.Error != "" || cat.FloorVersion != "0.2.4" {
		t.Fatalf("exact-stable catalog = %+v", cat)
	}
	if len(cat.Releases) != 2 || cat.Releases[0].Version != "0.2.5-rc.1" || cat.Releases[1].Version != "0.2.4" || !cat.Releases[1].IsFloor {
		t.Fatalf("exact-stable releases = %+v", cat.Releases)
	}
}

func TestRollbackManagerValidationAndPlistChecks(t *testing.T) {
	mgr := NewRollbackManager()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.json")
	// Rollback must require Beta channel enabled first.
	if cat := ListRollbackTargets(context.Background(), cfg); cat.Error == "" || !strings.Contains(cat.Error, "Beta") {
		t.Fatalf("expected Beta channel guard for targets, got %+v", cat)
	}
	if _, err := mgr.Start(cfg, RollbackRequest{Kind: "release", Version: "0.2.5"}); err == nil || !strings.Contains(err.Error(), "Beta") {
		t.Fatalf("expected Beta channel guard for start, got %v", err)
	}
	if err := SaveChannel(dir, ChannelBeta); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Start(cfg, RollbackRequest{Kind: "bogus"}); err == nil {
		t.Fatal("expected invalid kind error")
	}
	if _, err := mgr.Start(cfg, RollbackRequest{Kind: "release", Version: "bad"}); err == nil {
		t.Fatal("expected invalid version error")
	}
	if _, err := mgr.Start(cfg, RollbackRequest{Kind: "commit", Commit: "not-a-sha"}); err == nil {
		t.Fatal("expected invalid commit error")
	}
	if _, err := mgr.Apply(); err == nil {
		t.Fatal("expected apply before ready to fail")
	}

	validPlist := []byte(`{"CFBundleIdentifier":"io.github.lee-xeo.claude-cage","CFBundleExecutable":"Cage","CageVersion":"0.2.5"}`)
	if err := verifyDarwinBundleInfoPlist(validPlist, "0.2.5"); err != nil {
		t.Fatalf("valid plist rejected: %v", err)
	}
	if err := verifyDarwinBundleInfoPlist(validPlist, "0.2.4"); err == nil {
		t.Fatal("expected version mismatch rejection")
	}
	if got := parseDarwinTeamID("Authority=Developer ID\nTeamIdentifier=WBR2J2NFHN\n"); got != "WBR2J2NFHN" {
		t.Fatalf("parseDarwinTeamID = %q", got)
	}
	if got := parseDarwinTeamID("TeamIdentifier=not set\n"); got != "" {
		t.Fatalf("expected empty team for ad-hoc signature, got %q", got)
	}
}

func TestSelectRollbackCandidatesCoversAllFourDesktopPlatforms(t *testing.T) {
	makeMultiPlatformRelease := func(v string, pre bool) release {
		base := "https://github.com/" + repository + "/releases/download/v" + v + "/"
		digest := "sha256:" + strings.Repeat("a", 64)
		names := []string{
			"Cage-" + v + "-macos-arm64.dmg",
			"Cage-" + v + "-macos-amd64.dmg",
			"Cage-" + v + "-windows-amd64-setup.exe",
			"Cage-" + v + "-linux-amd64.deb",
		}
		assets := make([]asset, 0, len(names))
		for _, n := range names {
			assets = append(assets, asset{Name: n, URL: base + n, Size: 1024, Digest: digest, State: "uploaded"})
		}
		return release{Tag: "v" + v, Prerelease: pre, Assets: assets}
	}
	rs := []release{
		makeMultiPlatformRelease("0.2.4", false),
		makeMultiPlatformRelease("0.2.5", false),
		makeMultiPlatformRelease("0.2.6-beta.20261204.aaaaaaa", true),
		makeMultiPlatformRelease("0.2.6-beta.20261205.bbbbbbb", true),
	}
	for _, tc := range []struct {
		goos, goarch, wantSuffix string
	}{
		{"darwin", "arm64", "-macos-arm64.dmg"},
		{"darwin", "amd64", "-macos-amd64.dmg"},
		{"windows", "amd64", "-windows-amd64-setup.exe"},
		{"linux", "amd64", "-linux-amd64.deb"},
	} {
		t.Run(tc.goos+"-"+tc.goarch, func(t *testing.T) {
			got, floor, err := catalog.SelectRollbackCandidates(rs, "0.2.6-beta.20261205.bbbbbbb", tc.goos, tc.goarch, false)
			if err != nil || floor == nil || floor.Version != "0.2.5" {
				t.Fatalf("%s/%s floor = %#v, err = %v", tc.goos, tc.goarch, floor, err)
			}
			if len(got) != 2 || got[0].Version != "0.2.6-beta.20261204.aaaaaaa" || got[1].Version != "0.2.5" {
				t.Fatalf("%s/%s candidates = %#v", tc.goos, tc.goarch, got)
			}
			for _, c := range got {
				if !strings.HasSuffix(c.Archive.Name, tc.wantSuffix) {
					t.Fatalf("%s/%s archive = %q, want suffix %q", tc.goos, tc.goarch, c.Archive.Name, tc.wantSuffix)
				}
			}
		})
	}
}

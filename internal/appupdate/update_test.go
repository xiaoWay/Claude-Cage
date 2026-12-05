package appupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate/catalog"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

func fixtureRelease(v string, pre bool) release {
	return release{Tag: "v" + v, Prerelease: pre, Assets: []asset{{Name: "Cage-" + v + "-macos-arm64.dmg", URL: "https://github.com/" + repository + "/releases/download/v" + v + "/Cage-" + v + "-macos-arm64.dmg", Size: 3, Digest: "sha256:" + strings.Repeat("a", 64), State: "uploaded"}}}
}
func TestReleaseSelectionPreservesChannelsAndNumericPrereleases(t *testing.T) {
	rs := []release{fixtureRelease("0.2.0-alpha.9", true), fixtureRelease("0.2.0-alpha.10", true), fixtureRelease("0.1.0", false)}
	c, err := catalog.Select(rs, "0.2.0-alpha.1", "darwin", "arm64")
	if err != nil || c == nil || c.Version != "0.2.0-alpha.10" {
		t.Fatalf("selected %#v: %v", c, err)
	}
	rs = append(rs, fixtureRelease("0.2.0", false), fixtureRelease("0.3.0-alpha.1", true))
	c, err = catalog.Select(rs, "0.1.0", "darwin", "arm64")
	if err != nil || c == nil || c.Version != "0.2.0" {
		t.Fatalf("stable channel %#v: %v", c, err)
	}
	if c, err = catalog.Select(rs, "0.3.0", "darwin", "arm64"); err != nil || c != nil {
		t.Fatalf("downgrade: %#v %v", c, err)
	}
}

func TestBetaChannelSelectsPrereleasesFromStableAndGraduatesToStable(t *testing.T) {
	rs := []release{
		fixtureRelease("0.2.5", false),
		fixtureRelease("0.2.6-beta.1", true),
		fixtureRelease("0.2.6-beta.2", true),
	}
	// Stable channel ignores prereleases when current build is stable.
	if c, err := catalog.SelectForChannel(rs, "0.2.5", "darwin", "arm64", ChannelStable); err != nil || c != nil {
		t.Fatalf("stable channel should skip beta: %#v %v", c, err)
	}
	// Beta channel upgrades a stable install directly to the newest beta prerelease.
	c, err := catalog.SelectForChannel(rs, "0.2.5", "darwin", "arm64", ChannelBeta)
	if err != nil || c == nil || c.Version != "0.2.6-beta.2" || !c.Prerelease {
		t.Fatalf("beta channel from stable: %#v %v", c, err)
	}
	// Beta channel never downgrades.
	if c, err := catalog.SelectForChannel(rs, "0.2.6-beta.2", "darwin", "arm64", ChannelBeta); err != nil || c != nil {
		t.Fatalf("beta same version: %#v %v", c, err)
	}
	// Once 0.2.6 stable ships, both channels graduate to 0.2.6 (SemVer 0.2.6 > 0.2.6-beta.2).
	rs = append(rs, fixtureRelease("0.2.6", false))
	c, err = catalog.SelectForChannel(rs, "0.2.6-beta.2", "darwin", "arm64", ChannelStable)
	if err != nil || c == nil || c.Version != "0.2.6" || c.Prerelease {
		t.Fatalf("graduate to stable: %#v %v", c, err)
	}
}

func TestSelectRollbackCandidatesBoundsWindowToPreviousStableAndIntermediate(t *testing.T) {
	rs := []release{
		fixtureRelease("0.2.3", false),
		fixtureRelease("0.2.4", false),
		fixtureRelease("0.2.5-rc.1", true),
		fixtureRelease("0.2.5", false),
		fixtureRelease("0.2.6-beta.1", true),
		fixtureRelease("0.2.6-beta.2", true),
		fixtureRelease("0.2.6-beta.3", true),
	}

	// 1. On Beta 0.2.6-beta.3 -> window is [0.2.5, 0.2.6-beta.3): beta.2, beta.1, 0.2.5 (excludes 0.2.4 and 0.2.3).
	got, floor, err := catalog.SelectRollbackCandidates(rs, "0.2.6-beta.3", "darwin", "arm64", false)
	if err != nil || floor == nil || floor.Version != "0.2.5" {
		t.Fatalf("beta rollback floor = %#v, err = %v", floor, err)
	}
	wantBeta := []string{"0.2.6-beta.2", "0.2.6-beta.1", "0.2.5"}
	if len(got) != len(wantBeta) {
		t.Fatalf("beta rollback count = %d (%#v), want %v", len(got), got, wantBeta)
	}
	for i, w := range wantBeta {
		if got[i].Version != w {
			t.Fatalf("beta rollback[%d] = %q, want %q", i, got[i].Version, w)
		}
	}

	// 2. On main source build at 0.2.5 ahead of tag v0.2.5 (includeCurrentStable=true) -> floor is 0.2.5 itself.
	got, floor, err = catalog.SelectRollbackCandidates(rs, "0.2.5", "darwin", "arm64", true)
	if err != nil || floor == nil || floor.Version != "0.2.5" {
		t.Fatalf("main-ahead rollback floor = %#v, err = %v", floor, err)
	}
	if len(got) != 1 || got[0].Version != "0.2.5" || got[0].Prerelease {
		t.Fatalf("main-ahead rollback = %#v, want [0.2.5]", got)
	}

	// 3. On exact official stable 0.2.5 (includeCurrentStable=false) -> window is [0.2.4, 0.2.5): 0.2.5-rc.1, 0.2.4 (excludes 0.2.3).
	got, floor, err = catalog.SelectRollbackCandidates(rs, "0.2.5", "darwin", "arm64", false)
	if err != nil || floor == nil || floor.Version != "0.2.4" {
		t.Fatalf("stable rollback floor = %#v, err = %v", floor, err)
	}
	wantStable := []string{"0.2.5-rc.1", "0.2.4"}
	if len(got) != len(wantStable) {
		t.Fatalf("stable rollback count = %d (%#v), want %v", len(got), got, wantStable)
	}
	for i, w := range wantStable {
		if got[i].Version != w {
			t.Fatalf("stable rollback[%d] = %q, want %q", i, got[i].Version, w)
		}
	}
}

func TestChannelPreferencePersistenceAndValidation(t *testing.T) {
	dir := t.TempDir()
	if got := LoadChannel(dir); got != ChannelStable {
		t.Fatalf("default channel = %q, want %q", got, ChannelStable)
	}
	if err := SaveChannel(dir, "nightly"); err == nil {
		t.Fatal("expected invalid channel to be rejected")
	}
	if err := SaveChannel(dir, ChannelBeta); err != nil {
		t.Fatalf("SaveChannel beta: %v", err)
	}
	if got := LoadChannel(dir); got != ChannelBeta {
		t.Fatalf("loaded channel = %q, want %q", got, ChannelBeta)
	}
	if err := host.CheckPrivateFile(filepath.Join(dir, ChannelPreferenceFile)); err != nil {
		t.Fatalf("channel preference file must be private: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ChannelPreferenceFile), []byte("{invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := LoadChannel(dir); got != ChannelStable {
		t.Fatalf("corrupt channel file = %q, want fallback %q", got, ChannelStable)
	}
}
// An Intel Mac takes only the amd64 package; a release that published no
// Intel package is skipped rather than offering the Apple Silicon one.
func TestIntelMacSelectsOnlyItsOwnPackage(t *testing.T) {
	intel := func(v string) release {
		r := fixtureRelease(v, false)
		name := "Cage-" + v + "-macos-amd64.dmg"
		r.Assets = append(r.Assets, asset{Name: name, URL: "https://github.com/" + repository + "/releases/download/v" + v + "/" + name, Size: 3, Digest: "sha256:" + strings.Repeat("b", 64), State: "uploaded"})
		return r
	}
	c, err := catalog.Select([]release{intel("0.2.0"), fixtureRelease("0.3.0", false)}, "0.1.0", "darwin", "amd64")
	if err != nil || c == nil || c.Version != "0.2.0" || c.Archive.Name != "Cage-0.2.0-macos-amd64.dmg" {
		t.Fatalf("Intel Mac selected %#v: %v", c, err)
	}
	if c, err = catalog.Select([]release{intel("0.2.0")}, "0.1.0", "darwin", "arm64"); err != nil || c == nil || c.Archive.Name != "Cage-0.2.0-macos-arm64.dmg" {
		t.Fatalf("Apple Silicon selected %#v: %v", c, err)
	}
}

func TestRejectReleaseAssetOutsideRepositoryOrOversize(t *testing.T) {
	for _, mutate := range []func(*release){
		func(r *release) { r.Assets[0].URL = "https://evil.example/Cage.dmg" },
		func(r *release) { r.Assets[0].URL = "https://github.com/Other/App/releases/download/v0.2.0/Cage.dmg" },
		func(r *release) { r.Assets[0].Size = maxArchive + 1 },
		func(r *release) { r.Tag = "v../../malicious" },
		func(r *release) { r.Draft = true },
		func(r *release) { r.Assets[0].Digest = "" },
	} {
		r := fixtureRelease("0.2.0", false)
		mutate(&r)
		if c, err := catalog.Select([]release{r}, "0.1.0", "darwin", "arm64"); err != nil || c != nil {
			t.Fatalf("accepted %#v: %v", c, err)
		}
	}
}
func TestRedirectPolicyRejectsCredentialsAndHostLookalikes(t *testing.T) {
	for _, raw := range []string{"http://github.com/" + repository + "/releases/download/v1/a", "https://github.com.evil.example/a", "https://github.com@evil.example/a", "https://github.com:8443/" + repository + "/releases/download/v1/a", "https://evil.githubusercontent.com/a", "https://release-assets.githubusercontent.com.evil.example/a", "file:///tmp/Cage.app"} {
		u, _ := url.Parse(raw)
		if allowedURL(u, true) {
			t.Fatal("accepted", raw)
		}
	}
	u, _ := url.Parse("https://release-assets.githubusercontent.com/github-production-release-asset/a?signature=private")
	if !allowedURL(u, true) || allowedURL(u, false) {
		t.Fatal("CDN must be accepted only after a trusted asset redirect")
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func responseClient(body string, status int) *http.Client {
	return &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), ContentLength: -1, Request: r}, nil
	})}
}
func TestDownloadVerifiesSizeDigestAndPrivateFile(t *testing.T) {
	content := "Cage archive"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	a := fixtureRelease("0.2.0", false).Assets[0]
	a.Size = int64(len(content))
	downloadBackoff = 0
	for _, tc := range []struct {
		name, body, hash string
		ok               bool
	}{{"valid", content, digest, true}, {"hash", content, strings.Repeat("a", 64), false}, {"oversize", content + "x", digest, false}, {"short", content[:3], digest, false}} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "Cage.dmg")
			var received int64
			err := download(context.Background(), responseClient(tc.body, 200), a, tc.hash, path, func(n int64) { received = n }, func() {})
			if tc.ok {
				b, e := os.ReadFile(path)
				if err != nil || e != nil || string(b) != content || received != a.Size {
					t.Fatalf("download %q %v %v %d", b, err, e, received)
				}
				if host.CheckPrivateFile(path) != nil {
					t.Fatal("public file")
				}
			} else {
				if err == nil {
					t.Fatal("invalid download passed")
				}
				if _, e := os.Stat(path); !os.IsNotExist(e) {
					t.Fatal("invalid archive retained")
				}
			}
		})
	}
}
func TestChecksumListMustAgreeAndBelongToSameRelease(t *testing.T) {
	r := fixtureRelease("0.2.0", false)
	a := r.Assets[0]
	c := candidate{Version: "0.2.0", Archive: a, Checksums: asset{Name: "SHA256SUMS", URL: "https://github.com/" + repository + "/releases/download/v0.2.0/SHA256SUMS"}}
	valid := strings.Repeat("a", 64) + "  " + a.Name + "\n"
	if _, err := releaseDigest(context.Background(), responseClient(valid, 200), c); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{strings.Repeat("b", 64) + "  " + a.Name, valid + valid, "invalid"} {
		if _, err := releaseDigest(context.Background(), responseClient(body, 200), c); err == nil {
			t.Fatal("invalid list passed")
		}
	}
	c.Checksums.URL = "https://github.com/" + repository + "/releases/download/v0.1.0/SHA256SUMS"
	if _, err := releaseDigest(context.Background(), responseClient(valid, 200), c); err == nil {
		t.Fatal("cross-version list passed")
	}
}
func TestPrivateReleaseAndMissingProxyDoNotReportCurrent(t *testing.T) {
	// Keep this failure test independent of the host's actual network settings.
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	if _, err := findRelease(context.Background(), responseClient(`{"message":"Not Found"}`, 404), "0.1.0"); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if code := Run(filepath.Join(t.TempDir(), "config.json"), []string{"check"}, &output); code == 0 || strings.Contains(output.String(), `"phase":"current"`) {
		t.Fatal(code, output.String())
	}
}

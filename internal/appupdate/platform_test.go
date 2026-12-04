package appupdate

import (
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate/catalog"
)

func TestPlatformReleaseNeverInstallsAnotherPlatform(t *testing.T) {
	r := fixtureRelease("0.2.0", false)
	windowsAsset := r.Assets[0]
	windowsAsset.Name = "Cage-0.2.0-windows-amd64-setup.exe"
	windowsAsset.URL = "https://github.com/" + repository + "/releases/download/v0.2.0/" + windowsAsset.Name
	androidAsset := r.Assets[0]
	androidAsset.Name = "Cage-0.2.0-android-arm64.apk"
	androidAsset.URL = "https://github.com/" + repository + "/releases/download/v0.2.0/" + androidAsset.Name
	r.Assets = append(r.Assets, windowsAsset, androidAsset)
	for _, tc := range []struct{ os, arch, name string }{
		{"windows", "amd64", windowsAsset.Name},
		{"android", "arm64", androidAsset.Name},
		{"darwin", "arm64", r.Assets[0].Name},
	} {
		c, err := catalog.Select([]release{r}, "0.1.0", tc.os, tc.arch)
		if err != nil || c == nil || c.Archive.Name != tc.name {
			t.Fatalf("%s/%s: %#v %v", tc.os, tc.arch, c, err)
		}
	}
	if c, err := catalog.Select([]release{fixtureRelease("0.2.0", false)}, "0.1.0", "windows", "amd64"); err != nil || c != nil {
		t.Fatalf("macOS package selected on Windows: %#v %v", c, err)
	}
	linuxAsset := windowsAsset
	linuxAsset.Name = "Cage-0.2.0-linux-amd64.deb"
	linuxAsset.URL = "https://github.com/" + repository + "/releases/download/v0.2.0/" + linuxAsset.Name
	r.Assets = append(r.Assets, linuxAsset)
	if c, err := catalog.Select([]release{r}, "0.1.0", "linux", "amd64"); err != nil || c == nil || c.Archive.Name != linuxAsset.Name {
		t.Fatalf("Linux must learn about its newer package: %#v %v", c, err)
	}
	if _, err := catalog.Select([]release{r}, "0.1.0", "windows", "arm64"); err == nil {
		t.Fatal("unsupported architecture appeared up to date")
	}
}

func TestBetaChannelAppliesAcrossMacWindowsLinux(t *testing.T) {
	v := "0.2.6-beta.1"
	r := fixtureRelease(v, true)
	add := func(name string) {
		a := r.Assets[0]
		a.Name = name
		a.URL = "https://github.com/" + repository + "/releases/download/v" + v + "/" + name
		r.Assets = append(r.Assets, a)
	}
	add("Cage-" + v + "-macos-amd64.dmg")
	add("Cage-" + v + "-windows-amd64-setup.exe")
	add("Cage-" + v + "-linux-amd64.deb")

	for _, tc := range []struct{ os, arch, name string }{
		{"darwin", "arm64", "Cage-" + v + "-macos-arm64.dmg"},
		{"darwin", "amd64", "Cage-" + v + "-macos-amd64.dmg"},
		{"windows", "amd64", "Cage-" + v + "-windows-amd64-setup.exe"},
		{"linux", "amd64", "Cage-" + v + "-linux-amd64.deb"},
	} {
		if c, err := catalog.SelectForChannel([]release{r}, "0.2.5", tc.os, tc.arch, ChannelStable); err != nil || c != nil {
			t.Fatalf("%s/%s stable should skip beta: %#v %v", tc.os, tc.arch, c, err)
		}
		c, err := catalog.SelectForChannel([]release{r}, "0.2.5", tc.os, tc.arch, ChannelBeta)
		if err != nil || c == nil || c.Version != v || !c.Prerelease || c.Archive.Name != tc.name {
			t.Fatalf("%s/%s beta selected %#v: %v", tc.os, tc.arch, c, err)
		}
	}
}

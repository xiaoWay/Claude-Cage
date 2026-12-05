// Package catalog selects verifiable release assets for native application updates.
package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"
	"strings"

	"golang.org/x/mod/semver"
)

const Repository = "Lee-xeo/Claude-Cage"
const ReleasesURL = "https://api.github.com/repos/" + Repository + "/releases?per_page=100"

const (
	ChannelStable = "stable"
	ChannelBeta   = "beta"
)

func ValidChannel(channel string) bool {
	return channel == ChannelStable || channel == ChannelBeta
}

// Releases must stay below the limit of every published App that still updates
// in place; scripts/prepare-release-assets.mjs enforces that smaller limit.
const MaxArchive = 2 << 30

type Asset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
	State  string `json:"state"`
}
type Release struct {
	Tag             string  `json:"tag_name"`
	Draft           bool    `json:"draft"`
	Prerelease      bool    `json:"prerelease"`
	PublishedAt     string  `json:"published_at,omitempty"`
	TargetCommitish string  `json:"target_commitish,omitempty"`
	Assets          []Asset `json:"assets"`
}
type Candidate struct {
	Version     string `json:"version"`
	Prerelease  bool   `json:"prerelease,omitempty"`
	PublishedAt string `json:"publishedAt,omitempty"`
	Archive     Asset  `json:"archive"`
	Checksums   Asset  `json:"checksums"`
}

func archiveName(version, goos, goarch string) (string, error) {
	switch {
	case goos == "darwin" && goarch == "arm64":
		return "Cage-" + version + "-macos-arm64.dmg", nil
	case goos == "darwin" && goarch == "amd64":
		return "Cage-" + version + "-macos-amd64.dmg", nil
	case goos == "windows" && goarch == "amd64":
		return "Cage-" + version + "-windows-amd64-setup.exe", nil
	// Linux uses the Debian package manager to install this asset.
	case goos == "linux" && goarch == "amd64":
		return "Cage-" + version + "-linux-amd64.deb", nil
	case goos == "android" && goarch == "arm64":
		return "Cage-" + version + "-android-arm64.apk", nil
	default:
		return "", errors.New("此平台尚无 Cage 应用内更新发行包")
	}
}

func Select(releases []Release, current, goos, goarch string) (*Candidate, error) {
	return SelectForChannel(releases, current, goos, goarch, ChannelStable)
}

func buildCandidate(r Release, goos, goarch string) (*Candidate, bool) {
	if r.Draft || !strings.HasPrefix(r.Tag, "v") || !semver.IsValid(r.Tag) || semver.Canonical(r.Tag) != r.Tag {
		return nil, false
	}
	v := strings.TrimPrefix(r.Tag, "v")
	name, err := archiveName(v, goos, goarch)
	if err != nil {
		return nil, false
	}
	c := Candidate{
		Version:     v,
		Prerelease:  r.Prerelease || semver.Prerelease(r.Tag) != "",
		PublishedAt: r.PublishedAt,
	}
	for _, a := range r.Assets {
		if a.State != "uploaded" {
			continue
		}
		if a.Name == name && a.Size > 0 && a.Size <= MaxArchive {
			c.Archive = a
		}
		if a.Name == "SHA256SUMS" && a.Size > 0 && a.Size <= 64<<10 {
			c.Checksums = a
		}
	}
	if c.Archive.URL == "" {
		return nil, false
	}
	base := "https://github.com/" + Repository + "/releases/download/" + r.Tag + "/"
	if c.Archive.URL != base+name || (c.Checksums.URL != "" && c.Checksums.URL != base+"SHA256SUMS") {
		return nil, false
	}
	if c.Archive.Digest == "" && c.Checksums.URL == "" {
		return nil, false
	}
	return &c, true
}

func SelectForChannel(releases []Release, current, goos, goarch, channel string) (*Candidate, error) {
	if _, err := archiveName(current, goos, goarch); err != nil {
		return nil, err
	}
	currentTag := "v" + current
	if !semver.IsValid(currentTag) || semver.Canonical(currentTag) != currentTag {
		return nil, errors.New("当前应用版本无效，无法安全比较更新")
	}
	allowPrerelease := channel == ChannelBeta || semver.Prerelease(currentTag) != ""
	var best *Candidate
	for _, r := range releases {
		if r.Draft || !strings.HasPrefix(r.Tag, "v") || !semver.IsValid(r.Tag) || semver.Canonical(r.Tag) != r.Tag || semver.Compare(r.Tag, currentTag) <= 0 {
			continue
		}
		pre := r.Prerelease || semver.Prerelease(r.Tag) != ""
		if !allowPrerelease && pre {
			continue
		}
		if best != nil && semver.Compare(r.Tag, "v"+best.Version) <= 0 {
			continue
		}
		c, ok := buildCandidate(r, goos, goarch)
		if !ok {
			continue
		}
		best = c
	}
	return best, nil
}

// LatestStableRelease returns the highest published non-prerelease version tag
// (without leading "v") at or below current (when includeCurrentStable or
// current is a prerelease) or strictly below current (when running an exact
// stable release).
func LatestStableRelease(releases []Release, current string, includeCurrentStable bool) (string, bool) {
	currentTag := "v" + current
	if !semver.IsValid(currentTag) || semver.Canonical(currentTag) != currentTag {
		return "", false
	}
	allowEqual := includeCurrentStable || semver.Prerelease(currentTag) != ""
	best := ""
	for _, r := range releases {
		if r.Draft || r.Prerelease || !strings.HasPrefix(r.Tag, "v") || !semver.IsValid(r.Tag) || semver.Canonical(r.Tag) != r.Tag || semver.Prerelease(r.Tag) != "" {
			continue
		}
		cmp := semver.Compare(r.Tag, currentTag)
		if cmp > 0 || (cmp == 0 && !allowEqual) {
			continue
		}
		if best == "" || semver.Compare(r.Tag, "v"+best) > 0 {
			best = strings.TrimPrefix(r.Tag, "v")
		}
	}
	return best, best != ""
}

// SelectRollbackCandidates returns verified release candidates within the
// bounded rollback window [previousStable, current], ordered newest to oldest,
// together with the anchor stable release at the bottom of the window.
//
// When current is a Beta/prerelease (e.g. 0.2.6-beta.2) or a source build ahead
// of the latest stable tag (includeCurrentStable=true, e.g. 0.2.5 + main commits),
// the floor is the latest stable release <= current (0.2.5) and all releases
// between that floor and current are returned. When running an exact stable
// release (includeCurrentStable=false, e.g. 0.2.5), the floor is the previous
// stable release < current (0.2.4) and all releases in [0.2.4, 0.2.5) are returned.
func SelectRollbackCandidates(releases []Release, current, goos, goarch string, includeCurrentStable bool) ([]Candidate, *Candidate, error) {
	if _, err := archiveName(current, goos, goarch); err != nil {
		return nil, nil, err
	}
	currentTag := "v" + current
	if !semver.IsValid(currentTag) || semver.Canonical(currentTag) != currentTag {
		return nil, nil, errors.New("当前应用版本无效，无法安全计算可回滚版本")
	}
	var valid []Candidate
	seen := make(map[string]struct{})
	for _, r := range releases {
		c, ok := buildCandidate(r, goos, goarch)
		if !ok {
			continue
		}
		if _, dup := seen[c.Version]; dup {
			continue
		}
		seen[c.Version] = struct{}{}
		valid = append(valid, *c)
	}
	sort.Slice(valid, func(i, j int) bool {
		return semver.Compare("v"+valid[i].Version, "v"+valid[j].Version) > 0
	})
	currentIsPre := semver.Prerelease(currentTag) != ""
	allowFloorEqual := currentIsPre || includeCurrentStable
	var floor *Candidate
	for i := range valid {
		if valid[i].Prerelease {
			continue
		}
		cmp := semver.Compare("v"+valid[i].Version, currentTag)
		if cmp < 0 || (cmp == 0 && allowFloorEqual) {
			cp := valid[i]
			floor = &cp
			break
		}
	}
	if floor == nil {
		return nil, nil, nil
	}
	floorTag := "v" + floor.Version
	var out []Candidate
	for _, c := range valid {
		tag := "v" + c.Version
		if semver.Compare(tag, floorTag) < 0 {
			continue
		}
		cmpCurrent := semver.Compare(tag, currentTag)
		if cmpCurrent > 0 || (cmpCurrent == 0 && !includeCurrentStable) {
			continue
		}
		out = append(out, c)
	}
	return out, floor, nil
}

func DigestValue(raw string) (string, error) {
	if !strings.HasPrefix(raw, "sha256:") {
		return "", errors.New("发行包缺少有效的 SHA-256 摘要")
	}
	h := strings.TrimPrefix(raw, "sha256:")
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != sha256.Size {
		return "", errors.New("发行包 SHA-256 摘要无效")
	}
	return strings.ToLower(h), nil
}

func (c Candidate) SHA256(b []byte) (string, error) {
	var hash string
	if c.Archive.Digest != "" {
		var err error
		hash, err = DigestValue(c.Archive.Digest)
		if err != nil {
			return "", err
		}
	}
	if c.Checksums.URL == "" {
		if hash == "" {
			return "", errors.New("发行包缺少校验信息")
		}
		return hash, nil
	}
	found := ""
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != c.Archive.Name {
			continue
		}
		h, err := DigestValue("sha256:" + fields[0])
		if err != nil || found != "" {
			return "", errors.New("发行包校验清单无效或重复")
		}
		found = h
	}
	if found == "" || (hash != "" && hash != found) {
		return "", errors.New("发行包与校验清单的 SHA-256 不一致")
	}
	return found, nil
}

package appupdate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate/catalog"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
	"golang.org/x/mod/semver"
)

const (
	rollbackOfficialAppleTeamID     = "WBR2J2NFHN"
	rollbackOfficialBundleID        = "io.github.lee-xeo.claude-cage"
	rollbackOfficialWinPublisherKey = "4D26DB6B8D67E016770E2A8530A4BE81D8D82F5778ED9FC368119B6A3F795839"
	rollbackMaxCommits              = 30
	rollbackCacheDirName            = "rollback"
	rollbackBetaRequiredMsg         = "请先开启 Beta 内测更新通道，再使用版本回滚功能。"
)

// RollbackOption represents one verified rollback target within the bounded
// window [previousStable, current]: either an official signed GitHub Release
// (the previous stable release or an intermediate prerelease/Beta) or an
// intermediate main-branch source commit between that stable tag and current.
type RollbackOption struct {
	Kind        string `json:"kind"` // "release" | "commit"
	ID          string `json:"id"`
	Version     string `json:"version,omitempty"`
	Commit      string `json:"commit,omitempty"`
	Prerelease  bool   `json:"prerelease,omitempty"`
	IsFloor     bool   `json:"isFloor,omitempty"`
	Title       string `json:"title,omitempty"`
	PublishedAt string `json:"publishedAt,omitempty"`
	Size        int64  `json:"size,omitempty"`
}

// RollbackCatalog lists all verified targets eligible for rollback from the
// running build down to the previous stable release.
type RollbackCatalog struct {
	CurrentVersion string           `json:"currentVersion"`
	CurrentCommit  string           `json:"currentCommit,omitempty"`
	FloorVersion   string           `json:"floorVersion,omitempty"`
	FloorCommit    string           `json:"floorCommit,omitempty"`
	Releases       []RollbackOption `json:"releases,omitempty"`
	Commits        []RollbackOption `json:"commits,omitempty"`
	SourceNotice   string           `json:"sourceNotice,omitempty"`
	CheckedAt      string           `json:"checkedAt"`
	Error          string           `json:"error,omitempty"`
}

// RollbackRequest selects a rollback target returned by ListRollbackTargets.
type RollbackRequest struct {
	Kind           string `json:"kind"` // "release" | "commit"
	Version        string `json:"version,omitempty"`
	Commit         string `json:"commit,omitempty"`
	SwitchToStable *bool  `json:"switchToStable,omitempty"`
}

// RollbackStatus reports the live progress of preparing and applying a
// user-initiated rollback. Rollback strictly replaces only the Cage application
// program and never modifies user configs, settings, plugins, or VM disks.
type RollbackStatus struct {
	Phase          string   `json:"phase"`
	Kind           string   `json:"kind,omitempty"`
	TargetID       string   `json:"targetId,omitempty"`
	TargetVersion  string   `json:"targetVersion,omitempty"`
	TargetCommit   string   `json:"targetCommit,omitempty"`
	Prerelease     bool     `json:"prerelease,omitempty"`
	SwitchToStable bool     `json:"switchToStable,omitempty"`
	Platform       string   `json:"platform"`
	ReceivedBytes  int64    `json:"receivedBytes,omitempty"`
	TotalBytes     int64    `json:"totalBytes,omitempty"`
	ArtifactPath   string   `json:"artifactPath,omitempty"`
	InstallTarget  string   `json:"installTarget,omitempty"`
	InstallCommand string   `json:"installCommand,omitempty"`
	InPlace        bool     `json:"inPlace,omitempty"`
	Message        string   `json:"message,omitempty"`
	Error          string   `json:"error,omitempty"`
	Logs           []string `json:"logs,omitempty"`
	UpdatedAt      string   `json:"updatedAt,omitempty"`
}

// RollbackManager coordinates at most one concurrent rollback operation per
// local workbench process.
type RollbackManager struct {
	mu         sync.Mutex
	status     RollbackStatus
	cancel     context.CancelFunc
	stageDir   string
	configPath string
}

func NewRollbackManager() *RollbackManager {
	return &RollbackManager{
		status: RollbackStatus{
			Phase:    "idle",
			Platform: runtime.GOOS,
		},
	}
}

func (m *RollbackManager) Status() RollbackStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := m.status
	if len(m.status.Logs) > 0 {
		cp.Logs = append([]string(nil), m.status.Logs...)
	}
	return cp
}

func (m *RollbackManager) Active() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch m.status.Phase {
	case "preparing", "downloading", "verifying", "building", "applying":
		return true
	default:
		return false
	}
}

func (m *RollbackManager) setStatus(fn func(*RollbackStatus)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fn(&m.status)
	m.status.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
}

func (m *RollbackManager) appendLog(line string) {
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status.Logs = append(m.status.Logs, line)
	if len(m.status.Logs) > sourceMaxLogLines {
		m.status.Logs = m.status.Logs[len(m.status.Logs)-sourceMaxLogLines:]
	}
	m.status.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
}

func (m *RollbackManager) Cancel() RollbackStatus {
	m.mu.Lock()
	cancel := m.cancel
	stage := m.stageDir
	active := m.status.Phase == "preparing" || m.status.Phase == "downloading" || m.status.Phase == "verifying" || m.status.Phase == "building"
	if active || m.status.Phase == "ready" {
		m.stageDir = ""
		m.status.Phase = "cancelled"
		m.status.ArtifactPath = ""
		m.status.InstallCommand = ""
		m.status.Message = "已取消版本回滚并清理临时文件。"
		m.status.Error = ""
		m.status.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if stage != "" {
		_ = os.RemoveAll(stage)
	}
	return m.Status()
}

// ListRollbackTargets queries GitHub metadata (host network first, managed
// proxy fallback) and computes the verified rollback targets bounded by the
// previous stable release and the current build. Requires Beta channel enabled.
func ListRollbackTargets(ctx context.Context, configPath string) RollbackCatalog {
	if LoadChannel(filepath.Dir(configPath)) != ChannelBeta {
		b := version.CurrentBuild()
		return RollbackCatalog{
			CurrentVersion: b.Version,
			CurrentCommit:  b.Commit,
			CheckedAt:      time.Now().UTC().Format(time.RFC3339),
			Error:          rollbackBetaRequiredMsg,
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	client := updateClient(configPath)
	defer client.CloseIdleConnections()
	cat, _ := listRollbackTargets(ctx, client, version.CurrentBuild(), runtime.GOOS, runtime.GOARCH)
	return cat
}

type githubCompareResponse struct {
	Status     string `json:"status"`
	AheadBy    int    `json:"ahead_by"`
	BehindBy   int    `json:"behind_by"`
	BaseCommit struct {
		SHA string `json:"sha"`
	} `json:"base_commit"`
	Commits []struct {
		SHA    string `json:"sha"`
		Commit struct {
			Message   string `json:"message"`
			Committer struct {
				Date string `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	} `json:"commits"`
}

func listRollbackTargets(ctx context.Context, client *http.Client, b version.Build, goos, goarch string) (RollbackCatalog, []candidate) {
	out := RollbackCatalog{
		CurrentVersion: b.Version,
		CurrentCommit:  b.Commit,
		CheckedAt:      time.Now().UTC().Format(time.RFC3339),
	}
	var releases []release
	if err := metadata(ctx, client, releasesURL, &releases); err != nil {
		out.Error = err.Error()
		return out, nil
	}
	currentTag := "v" + b.Version
	if !semver.IsValid(currentTag) || semver.Canonical(currentTag) != currentTag {
		out.Error = "当前应用版本无效，无法安全计算可回滚版本"
		return out, nil
	}
	currentIsPre := semver.Prerelease(currentTag) != ""
	includeCurrentStable := false
	if !currentIsPre {
		hasCurrentStableRelease := false
		for _, r := range releases {
			if !r.Draft && !r.Prerelease && r.Tag == currentTag {
				hasCurrentStableRelease = true
				break
			}
		}
		if hasCurrentStableRelease {
			if b.Modified {
				includeCurrentStable = true
			} else if validCommit(b.Commit) {
				var cmp githubCompareResponse
				if err := metadata(ctx, client, repositoryAPI+"/compare/"+currentTag+"..."+b.Commit+"?per_page=1", &cmp); err == nil {
					if cmp.Status == "ahead" || cmp.Status == "diverged" {
						includeCurrentStable = true
					}
				}
			}
		}
	}

	candidates, floorCand, err := catalog.SelectRollbackCandidates(releases, b.Version, goos, goarch, includeCurrentStable)
	if err != nil {
		out.Error = err.Error()
		return out, nil
	}
	floorVer := ""
	if floorCand != nil {
		floorVer = floorCand.Version
	} else if v, ok := catalog.LatestStableRelease(releases, b.Version, includeCurrentStable); ok {
		floorVer = v
	}
	out.FloorVersion = floorVer

	for _, c := range candidates {
		out.Releases = append(out.Releases, RollbackOption{
			Kind:        "release",
			ID:          "release:" + c.Version,
			Version:     c.Version,
			Prerelease:  c.Prerelease,
			IsFloor:     floorVer != "" && c.Version == floorVer,
			PublishedAt: c.PublishedAt,
			Size:        c.Archive.Size,
		})
	}

	// Collect intermediate main-branch commits strictly between the floor stable
	// tag and the current build's commit (or current stable tag).
	if floorVer != "" {
		headRef := ""
		if validCommit(b.Commit) {
			headRef = b.Commit
		} else if !currentIsPre {
			headRef = currentTag
		}
		floorTag := "v" + floorVer
		if headRef != "" && headRef != floorTag {
			var cmp githubCompareResponse
			if err := metadata(ctx, client, repositoryAPI+"/compare/"+floorTag+"..."+headRef+"?per_page=50", &cmp); err != nil {
				out.SourceNotice = "当前构建提交未收录在上游仓库中，无法列出中间源码提交；仍可直接回滚到上方官方发行版。"
			} else {
				if validCommit(cmp.BaseCommit.SHA) {
					out.FloorCommit = cmp.BaseCommit.SHA
				}
				if cmp.Status == "ahead" && len(cmp.Commits) > 0 {
					for i := len(cmp.Commits) - 1; i >= 0 && len(out.Commits) < rollbackMaxCommits; i-- {
						entry := cmp.Commits[i]
						if !validCommit(entry.SHA) {
							continue
						}
						// Skip the exact commit currently running unless the build has local modifications.
						if entry.SHA == b.Commit && !b.Modified {
							continue
						}
						out.Commits = append(out.Commits, RollbackOption{
							Kind:        "commit",
							ID:          "commit:" + entry.SHA,
							Commit:      entry.SHA,
							Title:       firstCommitLine(entry.Commit.Message),
							PublishedAt: entry.Commit.Committer.Date,
						})
					}
				}
			}
		}
	}

	out.CheckedAt = time.Now().UTC().Format(time.RFC3339)
	return out, candidates
}

func firstCommitLine(msg string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(msg), "\n")
	line = strings.TrimSpace(line)
	if len(line) > 120 {
		runes := []rune(line)
		if len(runes) > 96 {
			return string(runes[:96]) + "…"
		}
	}
	return line
}

// Start validates the requested target against the live bounded rollback window
// [previousStable, current] and asynchronously downloads/verifies (for signed
// releases) or builds (for intermediate commits) the rollback artifact.
func (m *RollbackManager) Start(configPath string, req RollbackRequest) (RollbackStatus, error) {
	if LoadChannel(filepath.Dir(configPath)) != ChannelBeta {
		return m.Status(), errors.New(rollbackBetaRequiredMsg)
	}
	req.Kind = strings.TrimSpace(req.Kind)
	req.Version = strings.TrimSpace(strings.TrimPrefix(req.Version, "v"))
	req.Commit = strings.ToLower(strings.TrimSpace(req.Commit))

	switch req.Kind {
	case "release":
		if req.Version == "" || !semver.IsValid("v"+req.Version) || semver.Canonical("v"+req.Version) != "v"+req.Version {
			return m.Status(), errors.New("请选择有效的可回滚发行版本。")
		}
	case "commit":
		if !validCommit(req.Commit) {
			return m.Status(), errors.New("请选择有效的可回滚源码提交。")
		}
	default:
		return m.Status(), errors.New("不支持的回滚目标类型。")
	}

	m.mu.Lock()
	if m.status.Phase == "preparing" || m.status.Phase == "downloading" || m.status.Phase == "verifying" || m.status.Phase == "building" || m.status.Phase == "applying" {
		cp := m.status
		m.mu.Unlock()
		return cp, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.configPath = configPath
	if m.stageDir != "" {
		_ = os.RemoveAll(m.stageDir)
		m.stageDir = ""
	}
	targetID := req.Kind + ":" + req.Version
	if req.Kind == "commit" {
		targetID = "commit:" + req.Commit
	}
	switchToStable := false
	if req.SwitchToStable != nil {
		switchToStable = *req.SwitchToStable
	}
	m.status = RollbackStatus{
		Phase:          "preparing",
		Kind:           req.Kind,
		TargetID:       targetID,
		TargetVersion:  req.Version,
		TargetCommit:   req.Commit,
		SwitchToStable: switchToStable,
		Platform:       runtime.GOOS,
		Message:        "正在核对可回滚版本范围…",
		UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
	}
	snap := m.status
	m.mu.Unlock()

	go m.run(ctx, configPath, req)
	return snap, nil
}

func (m *RollbackManager) run(ctx context.Context, configPath string, req RollbackRequest) {
	defer func() {
		m.mu.Lock()
		m.cancel = nil
		m.mu.Unlock()
	}()

	client := updateClient(configPath)
	defer client.CloseIdleConnections()

	cat, candidates := listRollbackTargets(ctx, client, version.CurrentBuild(), runtime.GOOS, runtime.GOARCH)
	if cat.Error != "" {
		m.fail(errors.New(cat.Error))
		return
	}

	profileDir := filepath.Dir(configPath)
	rollbackRoot := filepath.Join(profileDir, rollbackCacheDirName)
	if err := host.EnsurePrivateDir(rollbackRoot); err != nil {
		m.fail(errors.New("无法创建私有回滚缓存目录。"))
		return
	}
	stageDir, err := os.MkdirTemp(rollbackRoot, "stage-*")
	if err != nil {
		m.fail(errors.New("无法创建回滚临时目录。"))
		return
	}
	m.mu.Lock()
	m.stageDir = stageDir
	m.mu.Unlock()

	cleanupStage := func() {
		_ = os.RemoveAll(stageDir)
		m.mu.Lock()
		if m.stageDir == stageDir {
			m.stageDir = ""
		}
		m.mu.Unlock()
	}

	if req.Kind == "release" {
		var selected *candidate
		for i := range candidates {
			if candidates[i].Version == req.Version {
				cp := candidates[i]
				selected = &cp
				break
			}
		}
		if selected == nil {
			cleanupStage()
			m.fail(errors.New("请求的版本不在允许回滚的范围内（仅支持回滚到上一个正式版及这之间的版本）。"))
			return
		}
		switchToStable := !selected.Prerelease
		if req.SwitchToStable != nil {
			switchToStable = *req.SwitchToStable && !selected.Prerelease
		}
		m.setStatus(func(s *RollbackStatus) {
			s.Prerelease = selected.Prerelease
			s.SwitchToStable = switchToStable
			s.TotalBytes = selected.Archive.Size
			s.Phase = "downloading"
			s.Message = fmt.Sprintf("正在下载 v%s 安装包…", selected.Version)
		})

		metaCtx, cancelMeta := context.WithTimeout(ctx, metadataTimeout)
		digest, err := releaseDigest(metaCtx, client, *selected)
		cancelMeta()
		if err != nil {
			cleanupStage()
			m.fail(err)
			return
		}
		archivePath := filepath.Join(stageDir, selected.Archive.Name)
		err = download(ctx, client, selected.Archive, digest, archivePath, func(n int64) {
			m.setStatus(func(s *RollbackStatus) {
				s.ReceivedBytes = n
				s.TotalBytes = selected.Archive.Size
				s.Message = fmt.Sprintf("正在下载 v%s 安装包…", selected.Version)
			})
		}, func() {
			m.setStatus(func(s *RollbackStatus) {
				s.Message = "连接中断，正在从已下载的位置继续…"
			})
		})
		if err != nil {
			cleanupStage()
			m.fail(err)
			return
		}

		m.setStatus(func(s *RollbackStatus) {
			s.Phase = "verifying"
			s.ReceivedBytes = selected.Archive.Size
			s.Message = fmt.Sprintf("下载校验通过，正在验证 v%s 应用签名与完整性…", selected.Version)
		})

		artifact, target, inPlace, installCmd, err := m.prepareVerifiedReleaseArtifact(ctx, archivePath, stageDir, *selected)
		if err != nil {
			cleanupStage()
			m.fail(err)
			return
		}

		m.setStatus(func(s *RollbackStatus) {
			s.Phase = "ready"
			s.ArtifactPath = artifact
			s.InstallTarget = target
			s.InPlace = inPlace
			s.InstallCommand = installCmd
			if runtime.GOOS == "linux" {
				s.Message = fmt.Sprintf("v%s 的 .deb 安装包已下载并校验完成。请在退出 Cage 后使用下方 APT 降级命令安装，用户目录 ~/.claude-cage 保持不变。", selected.Version)
			} else if inPlace {
				s.Message = fmt.Sprintf("v%s 已下载并验证通过。点击下方按钮将仅替换 Cage 程序并重启，用户配置、设置、插件与虚拟机数据保持不变。", selected.Version)
			} else {
				s.Message = fmt.Sprintf("v%s 已下载并验证通过。点击下方按钮将安装到 %s 并打开，用户配置与数据保持不变。", selected.Version, target)
			}
		})
		return
	}

	// Kind == "commit": verify the commit is inside the live bounded rollback window.
	var matched *RollbackOption
	for i := range cat.Commits {
		if cat.Commits[i].Commit == req.Commit {
			cp := cat.Commits[i]
			matched = &cp
			break
		}
	}
	if matched == nil {
		cleanupStage()
		m.fail(errors.New("请求的源码提交不在上一个正式版与当前版本之间，无法回滚。"))
		return
	}

	env := enrichedBuildEnv(os.Environ())
	if missing := missingToolchain(runtime.GOOS, env); len(missing) > 0 {
		cleanupStage()
		m.fail(fmt.Errorf("缺少本机源码打包所需工具：%s。请安装对应开发工具后重试，或直接选择官方发行版回滚。", strings.Join(missing, "、")))
		return
	}

	repoDir := filepath.Join(rollbackRoot, "repo")
	m.setStatus(func(s *RollbackStatus) {
		s.Phase = "building"
		s.Message = fmt.Sprintf("正在拉取提交 %s 源码…", matched.Commit[:12])
	})
	if err := syncRepoRef(ctx, repoDir, configPath, matched.Commit, env, m.runLogged, m.appendLog); err != nil {
		cleanBuildIntermediates(repoDir)
		cleanupStage()
		m.fail(err)
		return
	}
	verBytes, err := os.ReadFile(filepath.Join(repoDir, "VERSION"))
	if err != nil {
		cleanupStage()
		m.fail(errors.New("无法读取目标提交的 VERSION 文件。"))
		return
	}
	targetVer := strings.TrimSpace(string(verBytes))
	m.setStatus(func(s *RollbackStatus) {
		s.TargetVersion = targetVer
		s.Message = fmt.Sprintf("正在基于提交 %s 打包回滚程序（不影响用户配置与数据）…", matched.Commit[:12])
	})

	artifact, target, inPlace, installCmd, err := m.buildCommitForCurrentPlatform(ctx, repoDir, stageDir, targetVer, env)
	cleanBuildIntermediates(repoDir)
	if err != nil {
		cleanupStage()
		m.fail(err)
		return
	}
	m.setStatus(func(s *RollbackStatus) {
		s.Phase = "ready"
		s.ArtifactPath = artifact
		s.InstallTarget = target
		s.InPlace = inPlace
		s.InstallCommand = installCmd
		if runtime.GOOS == "linux" {
			s.Message = fmt.Sprintf("提交 %s 的 .deb 安装包已打包完成。请退出 Cage 后运行下方 APT 命令安装，用户目录 ~/.claude-cage 保持不变。", matched.Commit[:12])
		} else if inPlace {
			s.Message = fmt.Sprintf("提交 %s 已打包完成。点击下方按钮将仅替换 Cage 程序并重启，用户配置、设置、插件与虚拟机数据保持不变。", matched.Commit[:12])
		} else {
			s.Message = fmt.Sprintf("提交 %s 已打包完成。当前运行的是官方签名版，点击下方按钮将安装独立副本（%s），不覆盖官方版签名与用户配置。", matched.Commit[:12], filepath.Base(target))
		}
	})
}

func (m *RollbackManager) fail(err error) {
	if errors.Is(err, context.Canceled) {
		m.setStatus(func(s *RollbackStatus) {
			if s.Phase != "cancelled" {
				s.Phase = "cancelled"
				s.Message = "已取消版本回滚。"
				s.Error = ""
			}
		})
		return
	}
	m.setStatus(func(s *RollbackStatus) {
		s.Phase = "failed"
		s.Error = err.Error()
		s.Message = "版本回滚准备未完成。"
	})
}

func (m *RollbackManager) prepareVerifiedReleaseArtifact(ctx context.Context, archivePath, stageDir string, c candidate) (artifact, target string, inPlace bool, installCmd string, err error) {
	switch runtime.GOOS {
	case "darwin":
		mountDir := filepath.Join(stageDir, "mount")
		if err = host.EnsurePrivateDir(mountDir); err != nil {
			return "", "", false, "", errors.New("无法创建临时挂载目录。")
		}
		if out, attachErr := exec.CommandContext(ctx, "/usr/bin/hdiutil", "attach", "-readonly", "-nobrowse", "-noautoopen", "-mountpoint", mountDir, archivePath).CombinedOutput(); attachErr != nil {
			return "", "", false, "", fmt.Errorf("无法挂载回滚镜像：%s", strings.TrimSpace(string(out)))
		}
		defer func() {
			if exec.Command("/usr/bin/hdiutil", "detach", mountDir).Run() != nil {
				_ = exec.Command("/usr/bin/hdiutil", "detach", "-force", mountDir).Run()
			}
		}()
		srcApp := filepath.Join(mountDir, "Cage.app")
		outApp := filepath.Join(stageDir, "Cage.app")
		if out, copyErr := exec.CommandContext(ctx, "/usr/bin/ditto", srcApp, outApp).CombinedOutput(); copyErr != nil {
			return "", "", false, "", fmt.Errorf("提取回滚应用失败：%s", strings.TrimSpace(string(out)))
		}
		// Immediately free the downloaded DMG after extracting Cage.app.
		_ = os.Remove(archivePath)

		target, inPlace, err = verifyDarwinReleaseRollbackBundle(ctx, outApp, c.Version)
		if err != nil {
			return "", "", false, "", err
		}
		return outApp, target, inPlace, "", nil

	case "windows":
		if err = verifyWindowsRollbackInstaller(ctx, archivePath, c.Version); err != nil {
			return "", "", false, "", err
		}
		targetDir := resolveWindowsInstallTarget()
		return archivePath, targetDir, true, "", nil

	case "linux":
		cmd := fmt.Sprintf("sudo apt-get --no-remove --allow-downgrades install %q", archivePath)
		return archivePath, "/usr/lib/claude-cage", false, cmd, nil

	default:
		return "", "", false, "", fmt.Errorf("当前平台（%s）暂不支持应用内版本回滚。", runtime.GOOS)
	}
}

func verifyDarwinReleaseRollbackBundle(ctx context.Context, candidateApp, expectedVersion string) (target string, inPlace bool, err error) {
	plistPath := filepath.Join(candidateApp, "Contents", "Info.plist")
	rawPlist, err := exec.CommandContext(ctx, "/usr/bin/plutil", "-convert", "json", "-o", "-", plistPath).Output()
	if err != nil {
		return "", false, errors.New("无法读取回滚应用的 Info.plist。")
	}
	if err := verifyDarwinBundleInfoPlist(rawPlist, expectedVersion); err != nil {
		return "", false, err
	}
	if out, err := exec.CommandContext(ctx, "codesign", "--verify", "--deep", "--strict", candidateApp).CombinedOutput(); err != nil {
		return "", false, fmt.Errorf("回滚应用签名校验失败：%s", strings.TrimSpace(string(out)))
	}
	expectedTeam := rollbackOfficialAppleTeamID
	target, inPlace = resolveDarwinReleaseRollbackTarget()
	if inPlace {
		if currentTeam := darwinBundleTeamID(target); currentTeam != "" {
			expectedTeam = currentTeam
		}
	}
	candTeam := darwinBundleTeamID(candidateApp)
	if candTeam != expectedTeam {
		return "", false, fmt.Errorf("回滚应用的 Apple 开发者发布者不匹配（期望 %s，实际 %q）。", expectedTeam, candTeam)
	}
	arch := "arm64"
	if runtime.GOARCH == "amd64" {
		arch = "x86_64"
	}
	if err := exec.CommandContext(ctx, "/usr/bin/lipo", filepath.Join(candidateApp, "Contents", "MacOS", "Cage"), "-verify_arch", arch).Run(); err != nil {
		return "", false, errors.New("回滚应用架构与当前 Mac 不匹配。")
	}
	for _, name := range []string{"cage", "mihomo", "CageUpdateInstaller"} {
		if _, err := os.Stat(filepath.Join(candidateApp, "Contents", "Resources", name)); err != nil {
			return "", false, errors.New("回滚应用缺少必要组件。")
		}
	}
	if inPlace && !isDirWritable(filepath.Dir(target)) {
		return "", false, fmt.Errorf("没有权限直接替换 %s，请将 Cage.app 移至可写应用目录后重试，或前往 GitHub 发布页手动安装。", target)
	}
	return target, inPlace, nil
}

func verifyDarwinBundleInfoPlist(jsonData []byte, expectedVersion string) error {
	var info map[string]any
	if err := json.Unmarshal(jsonData, &info); err != nil {
		return errors.New("回滚应用的 Info.plist 格式无效。")
	}
	if id, _ := info["CFBundleIdentifier"].(string); id != rollbackOfficialBundleID {
		return errors.New("回滚应用包身份标识不匹配。")
	}
	if exe, _ := info["CFBundleExecutable"].(string); exe != "Cage" {
		return errors.New("回滚应用可执行入口无效。")
	}
	if ver, _ := info["CageVersion"].(string); ver != expectedVersion {
		return fmt.Errorf("回滚应用版本不匹配（期望 %s，实际 %s）。", expectedVersion, ver)
	}
	return nil
}

func resolveDarwinReleaseRollbackTarget() (string, bool) {
	home, _ := os.UserHomeDir()
	fallback := filepath.Join(home, "Applications", "Cage.app")
	exe, err := os.Executable()
	if err != nil {
		return fallback, false
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	bundle := darwinAppBundleFromExecutable(exe)
	if bundle == "" {
		return fallback, false
	}
	return bundle, true
}

func isDirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".cage-write-probe-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

func verifyWindowsRollbackInstaller(ctx context.Context, exePath, expectedVersion string) error {
	pwsh := findExecutableInEnv(os.Environ(), "powershell", "pwsh")
	if pwsh == "" {
		return errors.New("未找到 PowerShell，无法验证 Windows 回滚安装包签名。")
	}
	script := `$ErrorActionPreference = 'Stop'
$p = $env:CAGE_VERIFY_PATH
$want = $env:CAGE_VERIFY_VERSION
$wantKey = $env:CAGE_VERIFY_PUBKEY
$sig = Get-AuthenticodeSignature -FilePath $p
if ($sig.Status -ne 'Valid' -or -not $sig.SignerCertificate) { throw "安装包 Authenticode 签名无效（$($sig.Status)）" }
$cert = $sig.SignerCertificate
$spki = $cert.PublicKey.ExportSubjectPublicKeyInfo()
$sha = [System.BitConverter]::ToString([System.Security.Cryptography.SHA256]::Create().ComputeHash($spki)).Replace('-', '')
$subj = $cert.Subject
if ($sha -ne $wantKey -and -not ($subj -match 'O=LI SHI HAO' -and $subj -match 'C=CN')) {
  throw "安装包发布者证书与 Cage 官方发布者不匹配"
}
$ver = (Get-Item -LiteralPath $p).VersionInfo
if ($ver.ProductName -ne 'Cage' -or $ver.ProductVersion -ne $want) { throw "安装包产品或版本不匹配（期望 $want，实际 $($ver.ProductVersion)）" }
`
	cmd := exec.CommandContext(ctx, pwsh, "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Env = withEnvOverrides(os.Environ(), map[string]string{
		"CAGE_VERIFY_PATH":    exePath,
		"CAGE_VERIFY_VERSION": expectedVersion,
		"CAGE_VERIFY_PUBKEY":  rollbackOfficialWinPublisherKey,
	})
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("Windows 回滚安装包校验失败：%s", strings.TrimSpace(string(out)))
	}
	return nil
}

func resolveWindowsInstallTarget() string {
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		if _, err := os.Stat(filepath.Join(dir, "Cage.install-id")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if _, err := os.Stat(filepath.Join(parent, "Cage.install-id")); err == nil {
			return parent
		}
	}
	if localApp := os.Getenv("LOCALAPPDATA"); localApp != "" {
		return filepath.Join(localApp, "Programs", "Cage")
	}
	return ""
}

func (m *RollbackManager) buildCommitForCurrentPlatform(ctx context.Context, repoDir, stageDir, targetVer string, baseEnv []string) (artifact, target string, inPlace bool, installCmd string, err error) {
	switch runtime.GOOS {
	case "darwin":
		outApp := filepath.Join(stageDir, "Cage.app")
		buildEnv := withEnvOverrides(baseEnv, map[string]string{
			"CAGE_BUILD_OUTPUT": outApp,
		})
		if err = m.runLogged(ctx, repoDir, buildEnv, "bash", "scripts/build-app.sh"); err != nil {
			return "", "", false, "", fmt.Errorf("macOS 回滚源码打包失败：%w", err)
		}
		if err = m.runLogged(ctx, repoDir, buildEnv, "codesign", "--verify", "--deep", "--strict", outApp); err != nil {
			return "", "", false, "", errors.New("回滚打包的 Cage.app 完整性校验未通过。")
		}
		target, inPlace = resolveDarwinInstallTarget()
		return outApp, target, inPlace, "", nil

	case "linux":
		if runtime.GOARCH != "amd64" {
			return "", "", false, "", fmt.Errorf("Linux 本机源码回滚打包当前仅支持 x86_64（amd64），当前架构为 %s。", runtime.GOARCH)
		}
		if err = m.runLogged(ctx, repoDir, baseEnv, "bash", "scripts/package-linux.sh"); err != nil {
			return "", "", false, "", fmt.Errorf("Linux 回滚 .deb 打包失败：%w", err)
		}
		debName := fmt.Sprintf("Cage-%s-linux-amd64.deb", targetVer)
		deb := filepath.Join(repoDir, "_output", "releases", targetVer, "linux", debName)
		if _, statErr := os.Stat(deb); statErr != nil {
			return "", "", false, "", errors.New("未找到打包生成的 Linux .deb 安装包。")
		}
		stagedDeb := filepath.Join(stageDir, debName)
		if err = moveFile(deb, stagedDeb); err != nil {
			return "", "", false, "", fmt.Errorf("暂存 Linux .deb 安装包失败：%w", err)
		}
		cmd := fmt.Sprintf("sudo apt-get --no-remove --allow-downgrades install %q", stagedDeb)
		return stagedDeb, "/usr/lib/claude-cage", false, cmd, nil

	case "windows":
		if runtime.GOARCH != "amd64" {
			return "", "", false, "", fmt.Errorf("Windows 本机源码回滚打包当前仅支持 x64（amd64），当前架构为 %s。", runtime.GOARCH)
		}
		pwsh := findExecutableInEnv(baseEnv, "pwsh")
		if pwsh == "" {
			return "", "", false, "", errors.New("未找到 PowerShell 7（pwsh）。scripts/package-windows.ps1 需要 PowerShell 7.0 或更高版本。")
		}
		if err = m.runLogged(ctx, repoDir, baseEnv, pwsh, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", "scripts/package-windows.ps1"); err != nil {
			return "", "", false, "", fmt.Errorf("Windows 回滚安装包打包失败：%w", err)
		}
		outDir := filepath.Join(repoDir, "_output", "releases", targetVer, "windows")
		matches, _ := filepath.Glob(filepath.Join(outDir, fmt.Sprintf("Cage-%s-windows-amd64-setup*.exe", targetVer)))
		if len(matches) == 0 {
			return "", "", false, "", errors.New("未找到打包生成的 Windows 安装程序。")
		}
		sort.Strings(matches)
		stagedExe := filepath.Join(stageDir, filepath.Base(matches[0]))
		if err = moveFile(matches[0], stagedExe); err != nil {
			return "", "", false, "", fmt.Errorf("暂存 Windows 安装程序失败：%w", err)
		}
		return stagedExe, resolveWindowsInstallTarget(), true, "", nil

	default:
		return "", "", false, "", fmt.Errorf("当前平台（%s）暂不支持本机源码回滚打包。", runtime.GOOS)
	}
}

// Apply installs the already-verified rollback candidate without touching any
// user configuration, settings, plugins, or VM data.
func (m *RollbackManager) Apply() (RollbackStatus, error) {
	m.mu.Lock()
	st := m.status
	cfgPath := m.configPath
	if st.Phase != "ready" || st.ArtifactPath == "" {
		m.mu.Unlock()
		return st, errors.New("尚未完成回滚包准备，无法执行回滚。")
	}
	m.status.Phase = "applying"
	m.status.Message = "正在应用回滚程序（不修改用户配置与数据）…"
	m.status.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	m.mu.Unlock()

	if st.SwitchToStable && cfgPath != "" {
		_ = SaveChannel(filepath.Dir(cfgPath), ChannelStable)
	}

	switch runtime.GOOS {
	case "darwin":
		if err := applyDarwinBundleSwap(st.ArtifactPath, st.InstallTarget, st.InPlace, rollbackCacheDirName); err != nil {
			m.fail(err)
			return m.Status(), err
		}
		if !st.InPlace {
			m.setStatus(func(s *RollbackStatus) {
				s.Phase = "ready"
				s.Message = fmt.Sprintf("已安装并打开独立回滚副本：%s（用户配置与数据保持不变）。", st.InstallTarget)
			})
		} else {
			m.setStatus(func(s *RollbackStatus) {
				s.Message = "回滚替换已就绪，正在重启 Cage 以完成版本回滚…"
			})
		}
		return m.Status(), nil

	case "windows":
		if err := applyWindowsInstallerDetached(st.ArtifactPath, st.InstallTarget, rollbackCacheDirName); err != nil {
			m.fail(fmt.Errorf("无法启动 Windows 回滚安装程序：%w", err))
			return m.Status(), err
		}
		m.setStatus(func(s *RollbackStatus) {
			s.Message = "已启动静默回滚安装程序，将自动退出当前 Cage、恢复程序文件（保留用户配置与数据）并重新启动…"
		})
		return m.Status(), nil

	case "linux":
		m.setStatus(func(s *RollbackStatus) {
			s.Phase = "ready"
			s.Message = "请在退出 Cage 后于终端运行下方 APT 降级命令，仅替换系统程序包并保留用户目录。"
		})
		return m.Status(), nil

	default:
		err := fmt.Errorf("当前平台（%s）暂不支持自动应用回滚。", runtime.GOOS)
		m.fail(err)
		return m.Status(), err
	}
}

func (m *RollbackManager) runLogged(ctx context.Context, dir string, env []string, name string, args ...string) error {
	resolved := findExecutableInEnv(env, name)
	if resolved == "" {
		resolved = name
	}
	cmd := exec.CommandContext(ctx, resolved, args...)
	cmd.Dir = dir
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	var wg sync.WaitGroup
	readPipe := func(r io.Reader) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 512*1024)
		for sc.Scan() {
			m.appendLog(sc.Text())
		}
	}
	wg.Add(2)
	go readPipe(stdout)
	go readPipe(stderr)
	wg.Wait()
	return cmd.Wait()
}

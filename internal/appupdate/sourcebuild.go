package appupdate

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

const (
	sourceRepoURL     = "https://github.com/" + repository + ".git"
	sourceMaxLogLines = 80
)

// SourceUpdateStatus reports the live state of a local main-branch source build.
// It only ever replaces the Cage application bundle/package and never modifies
// user configuration, settings, plugins, or VM disks.
type SourceUpdateStatus struct {
	Phase          string   `json:"phase"`
	Message        string   `json:"message,omitempty"`
	CurrentCommit  string   `json:"currentCommit,omitempty"`
	TargetCommit   string   `json:"targetCommit,omitempty"`
	TargetVersion  string   `json:"targetVersion,omitempty"`
	Platform       string   `json:"platform"`
	ArtifactPath   string   `json:"artifactPath,omitempty"`
	InstallTarget  string   `json:"installTarget,omitempty"`
	InstallCommand string   `json:"installCommand,omitempty"`
	InPlace        bool     `json:"inPlace,omitempty"`
	Logs           []string `json:"logs,omitempty"`
	Error          string   `json:"error,omitempty"`
	UpdatedAt      string   `json:"updatedAt,omitempty"`
}

// SourceUpdater manages at most one concurrent main-branch source build per
// local workbench process.
type SourceUpdater struct {
	mu         sync.Mutex
	status     SourceUpdateStatus
	cancel     context.CancelFunc
	stageDir   string
	configPath string
}

func NewSourceUpdater() *SourceUpdater {
	return &SourceUpdater{
		status: SourceUpdateStatus{
			Phase:         "idle",
			Platform:      runtime.GOOS,
			CurrentCommit: version.CurrentBuild().Commit,
		},
	}
}

func (u *SourceUpdater) Status() SourceUpdateStatus {
	u.mu.Lock()
	defer u.mu.Unlock()
	cp := u.status
	if len(u.status.Logs) > 0 {
		cp.Logs = append([]string(nil), u.status.Logs...)
	}
	return cp
}

func (u *SourceUpdater) Active() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	switch u.status.Phase {
	case "checking", "syncing", "building", "applying":
		return true
	default:
		return false
	}
}

func (u *SourceUpdater) setStatus(fn func(*SourceUpdateStatus)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fn(&u.status)
	u.status.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
}

func (u *SourceUpdater) appendLog(line string) {
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.status.Logs = append(u.status.Logs, line)
	if len(u.status.Logs) > sourceMaxLogLines {
		u.status.Logs = u.status.Logs[len(u.status.Logs)-sourceMaxLogLines:]
	}
	u.status.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
}

func (u *SourceUpdater) Cancel() SourceUpdateStatus {
	u.mu.Lock()
	cancel := u.cancel
	stage := u.stageDir
	active := u.status.Phase == "checking" || u.status.Phase == "syncing" || u.status.Phase == "building"
	if active || u.status.Phase == "ready" {
		u.stageDir = ""
		u.status.Phase = "cancelled"
		u.status.ArtifactPath = ""
		u.status.InstallCommand = ""
		u.status.Message = "已取消源码同步与打包。"
		u.status.Error = ""
		u.status.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	u.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if stage != "" {
		_ = os.RemoveAll(stage)
	}
	return u.Status()
}

// Start launches an asynchronous fetch+build of github.com/Lee-xeo/Claude-Cage main.
func (u *SourceUpdater) Start(configPath string) (SourceUpdateStatus, error) {
	profileDir := filepath.Dir(configPath)
	if LoadChannel(profileDir) != ChannelBeta {
		return u.Status(), errors.New("请先开启 Beta 内测更新通道，再执行主分支源码打包升级。")
	}

	u.mu.Lock()
	if u.status.Phase == "checking" || u.status.Phase == "syncing" || u.status.Phase == "building" || u.status.Phase == "applying" {
		cp := u.status
		u.mu.Unlock()
		return cp, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	u.cancel = cancel
	u.configPath = configPath
	if u.stageDir != "" {
		_ = os.RemoveAll(u.stageDir)
		u.stageDir = ""
	}
	u.status = SourceUpdateStatus{
		Phase:         "checking",
		Message:       "正在检查本机构建工具链…",
		CurrentCommit: version.CurrentBuild().Commit,
		Platform:      runtime.GOOS,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
	}
	snap := u.status
	u.mu.Unlock()

	go u.run(ctx, configPath)
	return snap, nil
}

func (u *SourceUpdater) run(ctx context.Context, configPath string) {
	defer func() {
		u.mu.Lock()
		u.cancel = nil
		u.mu.Unlock()
	}()

	env := enrichedBuildEnv(os.Environ())
	missing := missingToolchain(runtime.GOOS, env)
	if len(missing) > 0 {
		u.fail(fmt.Errorf("缺少本机源码打包所需工具：%s。请安装对应开发工具后重试。", strings.Join(missing, "、")))
		return
	}

	profileDir := filepath.Dir(configPath)
	sourceRoot := filepath.Join(profileDir, "source-beta")
	if err := host.EnsurePrivateDir(sourceRoot); err != nil {
		u.fail(errors.New("无法创建私有源码缓存目录。"))
		return
	}
	repoDir := filepath.Join(sourceRoot, "repo")
	stageDir, err := os.MkdirTemp(sourceRoot, "stage-*")
	if err != nil {
		u.fail(errors.New("无法创建打包临时目录。"))
		return
	}
	u.mu.Lock()
	u.stageDir = stageDir
	u.mu.Unlock()

	u.setStatus(func(s *SourceUpdateStatus) {
		s.Phase = "syncing"
		s.Message = "正在同步 GitHub main 主分支最新源码…"
	})
	if err := u.syncMainRepo(ctx, repoDir, configPath, env); err != nil {
		u.fail(err)
		return
	}

	commit, err := gitOutput(ctx, repoDir, env, "rev-parse", "HEAD")
	if err != nil || !validCommit(commit) {
		u.fail(errors.New("无法读取同步后的 main 提交号。"))
		return
	}
	verBytes, err := os.ReadFile(filepath.Join(repoDir, "VERSION"))
	if err != nil {
		u.fail(errors.New("无法读取 main 分支的 VERSION 文件。"))
		return
	}
	targetVer := strings.TrimSpace(string(verBytes))
	u.setStatus(func(s *SourceUpdateStatus) {
		s.TargetCommit = commit
		s.TargetVersion = targetVer
		s.Phase = "building"
		s.Message = fmt.Sprintf("正在基于 main (%s) 打包 Cage 程序（不影响用户配置与数据）…", commit[:12])
	})

	artifact, target, inPlace, installCmd, err := u.buildForCurrentPlatform(ctx, repoDir, stageDir, targetVer, env)
	cleanBuildIntermediates(repoDir)
	if err != nil {
		_ = os.RemoveAll(stageDir)
		u.mu.Lock()
		if u.stageDir == stageDir {
			u.stageDir = ""
		}
		u.mu.Unlock()
		u.fail(err)
		return
	}

	u.setStatus(func(s *SourceUpdateStatus) {
		s.Phase = "ready"
		s.ArtifactPath = artifact
		s.InstallTarget = target
		s.InPlace = inPlace
		s.InstallCommand = installCmd
		if inPlace {
			s.Message = fmt.Sprintf("main (%s) 已打包完成。点击下方按钮将仅替换 Cage 程序并重启，用户配置、设置与虚拟机数据保持不变。", commit[:12])
		} else if runtime.GOOS == "darwin" {
			s.Message = fmt.Sprintf("main (%s) 已打包完成。当前运行的是官方签名版，点击下方按钮将安装独立副本（Cage Beta.app），不覆盖官方版签名与用户配置。", commit[:12])
		} else if runtime.GOOS == "linux" {
			s.Message = fmt.Sprintf("main (%s) 的 .deb 安装包已打包完成。请使用下方命令通过 APT 升级系统程序包，用户目录 ~/.claude-cage 保持不变。", commit[:12])
		} else {
			s.Message = fmt.Sprintf("main (%s) 安装包已打包完成。点击下方按钮将仅升级 Cage 程序目录，用户配置与数据保持不变。", commit[:12])
		}
	})
}

func (u *SourceUpdater) fail(err error) {
	if errors.Is(err, context.Canceled) {
		u.setStatus(func(s *SourceUpdateStatus) {
			if s.Phase != "cancelled" {
				s.Phase = "cancelled"
				s.Message = "已取消源码同步与打包。"
				s.Error = ""
			}
		})
		return
	}
	u.setStatus(func(s *SourceUpdateStatus) {
		s.Phase = "failed"
		s.Error = err.Error()
		s.Message = "源码打包未完成。"
	})
}

func (u *SourceUpdater) syncMainRepo(ctx context.Context, repoDir, configPath string, baseEnv []string) error {
	return syncRepoRef(ctx, repoDir, configPath, "main", baseEnv, u.runLogged, u.appendLog)
}

func syncRepoRef(
	ctx context.Context,
	repoDir, configPath, ref string,
	baseEnv []string,
	runLogged func(context.Context, string, []string, string, ...string) error,
	appendLog func(string),
) error {
	runGit := func(env []string) error {
		if ref == "main" {
			if _, err := os.Stat(filepath.Join(repoDir, ".git")); err != nil {
				_ = os.RemoveAll(repoDir)
				if err := runLogged(ctx, filepath.Dir(repoDir), env, "git", "clone", "--depth", "1", "--branch", "main", "--single-branch", sourceRepoURL, repoDir); err != nil {
					return err
				}
			} else {
				if err := runLogged(ctx, repoDir, env, "git", "remote", "set-url", "origin", sourceRepoURL); err != nil {
					return err
				}
				if err := runLogged(ctx, repoDir, env, "git", "fetch", "--depth", "1", "origin", "main"); err != nil {
					return err
				}
				if err := runLogged(ctx, repoDir, env, "git", "reset", "--hard", "FETCH_HEAD"); err != nil {
					return err
				}
			}
			return runLogged(ctx, repoDir, env, "git", "clean", "-fd")
		}
		if !validCommit(ref) {
			return errors.New("目标源码提交号无效。")
		}
		if _, err := os.Stat(filepath.Join(repoDir, ".git")); err != nil {
			_ = os.RemoveAll(repoDir)
			if err := os.MkdirAll(repoDir, 0o700); err != nil {
				return err
			}
			if err := runLogged(ctx, repoDir, env, "git", "init"); err != nil {
				return err
			}
			if err := runLogged(ctx, repoDir, env, "git", "remote", "add", "origin", sourceRepoURL); err != nil {
				return err
			}
		} else {
			if err := runLogged(ctx, repoDir, env, "git", "remote", "set-url", "origin", sourceRepoURL); err != nil {
				return err
			}
		}
		if err := runLogged(ctx, repoDir, env, "git", "fetch", "--depth", "1", "origin", ref); err != nil {
			if err2 := runLogged(ctx, repoDir, env, "git", "fetch", "origin", "main"); err2 != nil {
				return err
			}
		}
		if err := runLogged(ctx, repoDir, env, "git", "checkout", "--force", ref); err != nil {
			return err
		}
		return runLogged(ctx, repoDir, env, "git", "clean", "-fd")
	}

	err := runGit(baseEnv)
	if err == nil || ctx.Err() != nil {
		return err
	}
	if proxyURL := runningManagedProxyURL(ctx, configPath); proxyURL != "" {
		appendLog("主机直连拉取源码失败，正在尝试通过 Cage 所选代理重试…")
		proxyEnv := withEnvOverrides(baseEnv, map[string]string{
			"HTTP_PROXY":  proxyURL,
			"HTTPS_PROXY": proxyURL,
			"ALL_PROXY":   proxyURL,
			"http_proxy":  proxyURL,
			"https_proxy": proxyURL,
			"all_proxy":   proxyURL,
		})
		return runGit(proxyEnv)
	}
	return err
}

func runningManagedProxyURL(ctx context.Context, configPath string) string {
	cfg, err := cage.Load(configPath)
	if err != nil || cfg.ProxyURL == "" {
		return ""
	}
	profile := filepath.Dir(configPath)
	p, err := managedproxy.Applied(profile, cfg.ProxyURL, cfg.ProxyRevision)
	if err != nil || !managedproxy.Running(ctx, profile, p) {
		return ""
	}
	return cfg.ProxyURL
}

func (u *SourceUpdater) buildForCurrentPlatform(ctx context.Context, repoDir, stageDir, targetVer string, baseEnv []string) (artifact, target string, inPlace bool, installCmd string, err error) {
	switch runtime.GOOS {
	case "darwin":
		outApp := filepath.Join(stageDir, "Cage.app")
		buildEnv := withEnvOverrides(baseEnv, map[string]string{
			"CAGE_BUILD_OUTPUT": outApp,
		})
		if err = u.runLogged(ctx, repoDir, buildEnv, "bash", "scripts/build-app.sh"); err != nil {
			return "", "", false, "", fmt.Errorf("macOS 源码打包失败：%w", err)
		}
		if err = u.runLogged(ctx, repoDir, buildEnv, "codesign", "--verify", "--deep", "--strict", outApp); err != nil {
			return "", "", false, "", errors.New("新打包的 Cage.app 完整性校验未通过。")
		}
		target, inPlace = resolveDarwinInstallTarget()
		return outApp, target, inPlace, "", nil

	case "linux":
		if runtime.GOARCH != "amd64" {
			return "", "", false, "", fmt.Errorf("Linux 本机源码打包当前仅支持 x86_64（amd64），当前架构为 %s。", runtime.GOARCH)
		}
		if err = u.runLogged(ctx, repoDir, baseEnv, "bash", "scripts/package-linux.sh"); err != nil {
			return "", "", false, "", fmt.Errorf("Linux .deb 打包失败：%w", err)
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
		cmd := fmt.Sprintf("sudo apt-get --no-remove install %q", stagedDeb)
		return stagedDeb, "/usr/lib/claude-cage", false, cmd, nil

	case "windows":
		if runtime.GOARCH != "amd64" {
			return "", "", false, "", fmt.Errorf("Windows 本机源码打包当前仅支持 x64（amd64），当前架构为 %s。", runtime.GOARCH)
		}
		pwsh := findExecutableInEnv(baseEnv, "pwsh")
		if pwsh == "" {
			return "", "", false, "", errors.New("未找到 PowerShell 7（pwsh）。scripts/package-windows.ps1 需要 PowerShell 7.0 或更高版本。")
		}
		if err = u.runLogged(ctx, repoDir, baseEnv, pwsh, "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", "scripts/package-windows.ps1"); err != nil {
			return "", "", false, "", fmt.Errorf("Windows 安装包打包失败：%w", err)
		}
		outDir := filepath.Join(repoDir, "_output", "releases", targetVer, "windows")
		matches, _ := filepath.Glob(filepath.Join(outDir, fmt.Sprintf("Cage-%s-windows-amd64-setup*.exe", targetVer)))
		if len(matches) == 0 {
			return "", "", false, "", errors.New("未找到打包生成的 Windows 安装程序。")
		}
		sort.Strings(matches)
		exe := matches[0]
		stagedExe := filepath.Join(stageDir, filepath.Base(exe))
		if err = moveFile(exe, stagedExe); err != nil {
			return "", "", false, "", fmt.Errorf("暂存 Windows 安装程序失败：%w", err)
		}
		return stagedExe, resolveWindowsInstallTarget(), true, "", nil

	default:
		return "", "", false, "", fmt.Errorf("当前平台（%s）暂不支持本机源码自动打包。", runtime.GOOS)
	}
}

// Apply installs the already-built candidate without modifying any user profile,
// configuration, plugin, or VM data.
func (u *SourceUpdater) Apply() (SourceUpdateStatus, error) {
	u.mu.Lock()
	st := u.status
	if st.Phase != "ready" || st.ArtifactPath == "" {
		u.mu.Unlock()
		return st, errors.New("尚未完成源码打包，无法执行升级。")
	}
	u.status.Phase = "applying"
	u.status.Message = "正在应用新版本程序（不修改用户配置与数据）…"
	u.status.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	u.mu.Unlock()

	switch runtime.GOOS {
	case "darwin":
		if err := applyDarwinSourceUpdate(st.ArtifactPath, st.InstallTarget, st.InPlace); err != nil {
			u.fail(err)
			return u.Status(), err
		}
		if !st.InPlace {
			u.setStatus(func(s *SourceUpdateStatus) {
				s.Phase = "ready"
				s.Message = fmt.Sprintf("已安装并打开独立 Beta 副本：%s（官方签名版与全部用户配置保持不变）。", st.InstallTarget)
			})
		} else {
			u.setStatus(func(s *SourceUpdateStatus) {
				s.Message = "替换任务已就绪，正在重启 Cage 以完成程序升级…"
			})
		}
		return u.Status(), nil

	case "windows":
		if err := applyWindowsInstallerDetached(st.ArtifactPath, st.InstallTarget, "source-beta"); err != nil {
			u.fail(fmt.Errorf("无法启动 Windows 升级安装程序：%w", err))
			return u.Status(), err
		}
		u.setStatus(func(s *SourceUpdateStatus) {
			s.Message = "已启动静默升级程序，将自动退出当前 Cage、替换程序文件（保留用户配置与数据）并重新启动…"
		})
		return u.Status(), nil

	case "linux":
		u.setStatus(func(s *SourceUpdateStatus) {
			s.Phase = "ready"
			s.Message = "请在退出 Cage 后于终端运行下方 APT 升级命令，仅更新系统程序包并保留用户目录。"
		})
		return u.Status(), nil

	default:
		err := fmt.Errorf("当前平台（%s）暂不支持自动应用升级。", runtime.GOOS)
		u.fail(err)
		return u.Status(), err
	}
}

func resolveDarwinInstallTarget() (string, bool) {
	home, _ := os.UserHomeDir()
	fallback := filepath.Join(home, "Applications", "Cage Beta.app")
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
	// Never overwrite an official Apple Developer ID signed install with an
	// ad-hoc source build (that would break TeamID continuity and Keychain/Touch ID).
	if isOfficialDarwinSignedBundle(bundle) {
		return fallback, false
	}
	return bundle, true
}

func darwinAppBundleFromExecutable(exe string) string {
	// Expected: <path>/Cage.app/Contents/Resources/cage or <path>/Cage.app/Contents/MacOS/Cage
	clean := filepath.Clean(exe)
	parent := filepath.Dir(clean)
	grand := filepath.Dir(parent)
	if filepath.Base(grand) == "Contents" {
		app := filepath.Dir(grand)
		if strings.HasSuffix(app, ".app") {
			return app
		}
	}
	return ""
}

func darwinBundleTeamID(bundle string) string {
	out, err := exec.Command("codesign", "-dv", "--verbose=4", bundle).CombinedOutput()
	if err != nil {
		return ""
	}
	return parseDarwinTeamID(string(out))
}

func parseDarwinTeamID(output string) string {
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "TeamIdentifier=") {
			team := strings.TrimSpace(strings.TrimPrefix(line, "TeamIdentifier="))
			if team != "" && team != "not set" {
				return team
			}
		}
	}
	return ""
}

func isOfficialDarwinSignedBundle(bundle string) bool {
	return darwinBundleTeamID(bundle) != ""
}

func applyDarwinSourceUpdate(artifactApp, targetApp string, inPlace bool) error {
	return applyDarwinBundleSwap(artifactApp, targetApp, inPlace, "source-beta")
}

func applyDarwinBundleSwap(artifactApp, targetApp string, inPlace bool, cacheRootName string) error {
	if !strings.HasSuffix(artifactApp, ".app") || !strings.HasSuffix(targetApp, ".app") {
		return errors.New("macOS 应用路径无效。")
	}
	if err := os.MkdirAll(filepath.Dir(targetApp), 0o755); err != nil {
		return fmt.Errorf("无法创建应用目录：%w", err)
	}
	if !inPlace {
		// Install side-by-side without touching official app or user data.
		stage := targetApp + ".staging"
		backup := targetApp + ".previous"
		_ = os.RemoveAll(stage)
		_ = os.RemoveAll(backup)
		if out, err := exec.Command("ditto", artifactApp, stage).CombinedOutput(); err != nil {
			return fmt.Errorf("复制应用副本失败：%s", strings.TrimSpace(string(out)))
		}
		if _, err := os.Stat(targetApp); err == nil {
			if err := os.Rename(targetApp, backup); err != nil {
				_ = os.RemoveAll(stage)
				return fmt.Errorf("备份旧版副本失败：%w", err)
			}
		}
		if err := os.Rename(stage, targetApp); err != nil {
			if _, berr := os.Stat(backup); berr == nil {
				_ = os.Rename(backup, targetApp)
			}
			return fmt.Errorf("安装应用副本失败：%w", err)
		}
		_ = os.RemoveAll(backup)
		// Clean staging and cache root after side-by-side install succeeds.
		cacheRoot := filepath.Dir(filepath.Dir(artifactApp))
		if cacheRootName != "" && filepath.Base(cacheRoot) == cacheRootName {
			_ = os.RemoveAll(cacheRoot)
		} else {
			_ = os.RemoveAll(filepath.Dir(artifactApp))
		}
		_ = exec.Command("open", "-n", targetApp).Start()
		return nil
	}

	// Detached helper waits for the current Cage.app to quit, swaps ONLY the .app
	// bundle with rollback protection, cleans caches, and reopens the target bundle.
	script := `set -euo pipefail
TARGET="$1"
CANDIDATE="$2"
CACHE_ROOT_NAME="$3"
BACKUP="${TARGET}.previous.$$"
STAGE_PARENT="$(dirname "$CANDIDATE")"
CACHE_ROOT="$(dirname "$STAGE_PARENT")"
STAGE="${STAGE_PARENT}/Cage-swap.app"

if ! osascript -e "tell application \"$TARGET\" to quit" >/dev/null 2>&1; then
  MAIN_PIDS="$(/usr/sbin/lsof -n -P -a -d txt -t -- "$TARGET/Contents/MacOS/Cage" 2>/dev/null || true)"
  if [[ -n "$MAIN_PIDS" ]]; then
    kill -TERM $MAIN_PIDS >/dev/null 2>&1 || true
  fi
fi
for _ in $(seq 1 90); do
  if ! /usr/sbin/lsof -n -P -a -d txt -t -- "$TARGET/Contents/MacOS/Cage" "$TARGET/Contents/Resources/cage" >/dev/null 2>&1; then
    break
  fi
  sleep 0.5
done
if /usr/sbin/lsof -n -P -a -d txt -t -- "$TARGET/Contents/MacOS/Cage" "$TARGET/Contents/Resources/cage" >/dev/null 2>&1; then
  exit 1
fi
rm -rf "$STAGE" "$BACKUP"
ditto "$CANDIDATE" "$STAGE"
xattr -cr "$STAGE" >/dev/null 2>&1 || true
if [[ -e "$TARGET" ]]; then
  mv "$TARGET" "$BACKUP"
fi
if mv "$STAGE" "$TARGET"; then
  if codesign --verify --deep --strict "$TARGET" >/dev/null 2>&1; then
    rm -rf "$BACKUP" "$STAGE_PARENT"
    if [[ -n "$CACHE_ROOT_NAME" && "$(basename "$CACHE_ROOT")" == "$CACHE_ROOT_NAME" ]]; then
      rm -rf "$CACHE_ROOT"
    fi
    open -n "$TARGET"
    exit 0
  fi
  rm -rf "$TARGET"
fi
if [[ -e "$BACKUP" ]]; then
  mv "$BACKUP" "$TARGET"
  open -n "$TARGET" || true
fi
exit 1
`
	cmd := exec.Command("/bin/bash", "-c", script, "cage-bundle-apply", targetApp, artifactApp, cacheRootName)
	detachCommand(cmd)
	return cmd.Start()
}

// applyWindowsInstallerDetached launches a detached PowerShell helper that
// gracefully closes Cage processes inside targetDir, runs the NSIS installer
// silently with /S /UPDATE (/D=targetDir) so CageData and %USERPROFILE%\.claude-cage
// remain untouched, cleans up the staging/cache directory on success, and
// relaunches Cage.exe.
func applyWindowsInstallerDetached(installerExe, targetDir, cacheRootName string) error {
	if installerExe == "" {
		return errors.New("Windows 安装程序路径无效。")
	}
	env := enrichedBuildEnv(os.Environ())
	shell := findExecutableInEnv(env, "powershell", "pwsh")
	if shell == "" {
		return errors.New("未找到 PowerShell，无法执行静默更新。")
	}
	script := `$ErrorActionPreference = 'SilentlyContinue'
$installer = $env:CAGE_APPLY_INSTALLER
$target = $env:CAGE_APPLY_TARGET
$cacheName = $env:CAGE_APPLY_CACHE_ROOT_NAME
$selfPid = [int]$env:CAGE_APPLY_SELF_PID
Start-Sleep -Milliseconds 1200

if ($target) {
  $norm = [IO.Path]::GetFullPath($target).TrimEnd('\') + '\'
  $procs = Get-CimInstance Win32_Process | Where-Object {
    $_.ExecutablePath -and $_.ExecutablePath.StartsWith($norm, [StringComparison]::OrdinalIgnoreCase)
  }
  foreach ($p in $procs) {
    try {
      $gp = Get-Process -Id $p.ProcessId -ErrorAction Stop
      if ($gp.MainWindowHandle -ne 0) { [void]$gp.CloseMainWindow() }
    } catch {}
  }
  $deadline = (Get-Date).AddSeconds(20)
  while ((Get-Date) -lt $deadline) {
    $alive = @(Get-CimInstance Win32_Process | Where-Object {
      $_.ExecutablePath -and $_.ExecutablePath.StartsWith($norm, [StringComparison]::OrdinalIgnoreCase)
    })
    if ($alive.Count -eq 0) { break }
    Start-Sleep -Milliseconds 500
  }
  $remaining = @(Get-CimInstance Win32_Process | Where-Object {
    $_.ExecutablePath -and $_.ExecutablePath.StartsWith($norm, [StringComparison]::OrdinalIgnoreCase)
  })
  foreach ($p in $remaining) {
    try { Stop-Process -Id $p.ProcessId -Force -ErrorAction SilentlyContinue } catch {}
  }
  Start-Sleep -Milliseconds 800
}

$argLine = '/S /UPDATE'
if ($target) {
  $cleanTarget = [IO.Path]::GetFullPath($target).TrimEnd('\')
  $argLine = '/S /UPDATE /D=' + $cleanTarget
}
$proc = Start-Process -FilePath $installer -ArgumentList $argLine -WorkingDirectory (Split-Path -Parent $installer) -Wait -PassThru
if ($proc -and $proc.ExitCode -eq 0) {
  $stageDir = Split-Path -Parent $installer
  $cacheRoot = Split-Path -Parent $stageDir
  if ($cacheName -and (Split-Path -Leaf $cacheRoot) -eq $cacheName) {
    Remove-Item -LiteralPath $cacheRoot -Recurse -Force -ErrorAction SilentlyContinue
  } else {
    Remove-Item -LiteralPath $stageDir -Recurse -Force -ErrorAction SilentlyContinue
  }
  if ($target) {
    $cageExe = Join-Path $target 'Cage.exe'
    if (Test-Path -LiteralPath $cageExe) {
      Start-Process -FilePath $cageExe -WorkingDirectory $target
    }
  }
}
`
	cmd := exec.Command(shell, "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", script)
	cmd.Env = withEnvOverrides(env, map[string]string{
		"CAGE_APPLY_INSTALLER":       installerExe,
		"CAGE_APPLY_TARGET":          targetDir,
		"CAGE_APPLY_CACHE_ROOT_NAME": cacheRootName,
		"CAGE_APPLY_SELF_PID":        fmt.Sprintf("%d", os.Getpid()),
	})
	detachCommand(cmd)
	return cmd.Start()
}

func cleanBuildIntermediates(repoDir string) {
	if repoDir == "" {
		return
	}
	for _, rel := range []string{
		"_output",
		filepath.Join("ui", "node_modules"),
		filepath.Join("ui", ".generated"),
		filepath.Join("internal", "workbench", "web"),
		filepath.Join("internal", "limaembed", "assets"),
		filepath.Join("internal", "tailnetassets", "assets"),
	} {
		_ = os.RemoveAll(filepath.Join(repoDir, rel))
	}
}

func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	_ = os.Remove(src)
	return nil
}

func (u *SourceUpdater) runLogged(ctx context.Context, dir string, env []string, name string, args ...string) error {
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
			u.appendLog(sc.Text())
		}
	}
	wg.Add(2)
	go readPipe(stdout)
	go readPipe(stderr)
	wg.Wait()
	return cmd.Wait()
}

func gitOutput(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	gitBin := findExecutableInEnv(env, "git")
	if gitBin == "" {
		gitBin = "git"
	}
	cmd := exec.CommandContext(ctx, gitBin, args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func enrichedBuildEnv(base []string) []string {
	home, _ := os.UserHomeDir()
	var extras []string
	if runtime.GOOS == "windows" {
		programFiles := os.Getenv("ProgramFiles")
		if programFiles == "" {
			programFiles = `C:\Program Files`
		}
		programFilesX86 := os.Getenv("ProgramFiles(x86)")
		if programFilesX86 == "" {
			programFilesX86 = `C:\Program Files (x86)`
		}
		extras = append(extras,
			filepath.Join(programFiles, "PowerShell", "7"),
			filepath.Join(programFiles, "Git", "cmd"),
			filepath.Join(programFiles, "Go", "bin"),
			filepath.Join(programFiles, "nodejs"),
			filepath.Join(programFiles, "dotnet"),
			filepath.Join(programFiles, "7-Zip"),
			filepath.Join(programFilesX86, "NSIS"),
			filepath.Join(programFiles, "NSIS"),
		)
		if home != "" {
			extras = append(extras, filepath.Join(home, "go", "bin"), filepath.Join(home, ".local", "bin"))
		}
	} else {
		extras = append(extras, "/opt/homebrew/bin", "/opt/homebrew/sbin", "/usr/local/bin", "/usr/local/go/bin")
		if home != "" {
			extras = append(extras, filepath.Join(home, ".local", "bin"), filepath.Join(home, "go", "bin"), filepath.Join(home, ".cargo", "bin"))
			if matches, _ := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin")); len(matches) > 0 {
				sort.Sort(sort.Reverse(sort.StringSlice(matches)))
				extras = append(extras, matches[0])
			}
		}
	}
	var currentPath string
	var out []string
	for _, kv := range base {
		k, v, ok := strings.Cut(kv, "=")
		if ok && strings.EqualFold(k, "PATH") {
			currentPath = v
			continue
		}
		out = append(out, kv)
	}
	seen := make(map[string]struct{})
	var merged []string
	addPath := func(p string) {
		if p == "" {
			return
		}
		if _, dup := seen[p]; dup {
			return
		}
		seen[p] = struct{}{}
		merged = append(merged, p)
	}
	for _, p := range filepath.SplitList(currentPath) {
		addPath(p)
	}
	for _, p := range extras {
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			addPath(p)
		}
	}
	out = append(out, "PATH="+strings.Join(merged, string(os.PathListSeparator)))
	return out
}

func withEnvOverrides(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			if _, replaced := overrides[k]; replaced {
				continue
			}
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

func findExecutableInEnv(env []string, names ...string) string {
	var pathVal string
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.EqualFold(k, "PATH") {
			pathVal = v
			break
		}
	}
	exts := []string{""}
	if runtime.GOOS == "windows" {
		exts = []string{"", ".exe", ".cmd", ".bat"}
	}
	for _, dir := range filepath.SplitList(pathVal) {
		if dir == "" {
			continue
		}
		for _, name := range names {
			for _, ext := range exts {
				cand := filepath.Join(dir, name+ext)
				info, err := os.Stat(cand)
				if err != nil || info.IsDir() {
					continue
				}
				if runtime.GOOS == "windows" || info.Mode()&0o111 != 0 {
					return cand
				}
			}
		}
	}
	return ""
}

func requiredToolsForPlatform(goos string) [][]string {
	switch goos {
	case "darwin":
		return [][]string{{"git"}, {"go"}, {"node"}, {"npm"}, {"uv"}, {"xcrun"}, {"iconutil"}}
	case "linux":
		return [][]string{{"git"}, {"go"}, {"node"}, {"npm"}, {"cc", "gcc"}, {"pkg-config"}, {"dpkg-deb"}, {"dpkg-shlibdeps"}}
	case "windows":
		return [][]string{{"git"}, {"go"}, {"node"}, {"npm"}, {"pwsh"}, {"dotnet"}, {"makensis"}, {"7z", "7zz"}}
	default:
		return nil
	}
}

func missingToolchain(goos string, env []string) []string {
	var missing []string
	for _, group := range requiredToolsForPlatform(goos) {
		if findExecutableInEnv(env, group...) == "" {
			missing = append(missing, strings.Join(group, "/"))
		}
	}
	return missing
}

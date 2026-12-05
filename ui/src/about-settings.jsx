import React, { useEffect, useRef, useState } from "react";
import { AlertTriangle, ArrowDownToLine, ExternalLink, Hammer, History, LoaderCircle, RefreshCw, RotateCcw, X } from "lucide-react";
import { api, native, nativeAvailable } from "./api";
import { Modal } from "./modal";
import "./about-settings.css";
import { activeInterfaceLanguage, useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";

const repository = "https://github.com/Lee-xeo/Claude-Cage";
const activeSourcePhases = new Set(["checking", "syncing", "building", "applying"]);
const activeRollbackPhases = new Set(["preparing", "downloading", "verifying", "building", "applying"]);
const activeAppUpdatePhases = new Set(["checking", "downloading", "downloaded", "verifying", "installing"]);
const sourceMessages = {
  current: "已与主分支同步",
  available: "主分支有新提交",
  ahead: "当前构建的提交领先于主分支",
  diverged: "当前构建与主分支存在分叉，请核对差异",
  unknown: "此构建缺少提交信息，无法核对是否最新",
};
const releaseMessages = {
  current: "已是最新发行版（含预发行）",
  available: "发现新发行版",
  ahead: "当前版本高于最新发行版",
  unknown: "当前版本无法比较，请核对发行说明",
  missing: "暂无可比较的公开发行版",
};

function RepositoryLink({ kind, onError, children }) {
  const url = `${repository}/${kind === "source" ? "commits/main" : "releases"}`;
  return <a href={url} target="_blank" rel="noopener noreferrer" onClick={async event => {
    if (!nativeAvailable()) return;
    event.preventDefault();
    try { await native("appReference", { kind }); }
    catch (error) { onError(error.message); }
  }}>{children}<ExternalLink size={13} aria-hidden="true" /></a>;
}

function CheckResult({ label, item, source, onError, children }) {
  const tr = useTranslation();
  return <section className="about-result" aria-label={tr(label)}>
    <h4>{tr(label)}</h4>
    {!item ? <p className="footnote">{tr("尚未检查")}</p> : <>
      <p className={item.error ? "error-message" : "about-result-status"}>
        {item.error
          ? localizeBackendMessage(item.error, tr)
          : tr((source ? sourceMessages : releaseMessages)[item.status])}
      </p>
      {item.retryAt && <p className="footnote">{tr("可于") + " "}{new Date(item.retryAt).toLocaleString(activeInterfaceLanguage())}{" " + tr("后重试")}</p>}
      {source && item.commit && <p className="about-result-detail">{tr("主分支提交") + " "}<code title={item.commit}>{item.commit.slice(0, 12)}</code></p>}
      {source && item.status === "available" && item.aheadBy > 0 && <p className="footnote">{tr("主分支新增") + " "}{item.aheadBy}{" " + tr("个提交")}</p>}
      {!source && item.version && <p className="about-result-detail">{item.version} · {item.prerelease ? tr("预发行版") : tr("正式版")}</p>}
      <RepositoryLink kind={source ? "source" : "releases"} onError={onError}>{source ? tr("查看源码提交") : tr("查看发行说明与下载")}</RepositoryLink>
    </>}
    {children}
  </section>;
}

export function AboutSettings({ appUpdates = null }) {
  const tr = useTranslation();
  const [build, setBuild] = useState(null);
  const [channel, setChannel] = useState("stable");
  const [channelSaving, setChannelSaving] = useState(false);
  const [channelFeedback, setChannelFeedback] = useState("");
  const [betaConfirmOpen, setBetaConfirmOpen] = useState(false);
  const [sourceUpdate, setSourceUpdate] = useState({ phase: "idle" });
  const [sourceActionBusy, setSourceActionBusy] = useState(false);
  const [rollbackCatalog, setRollbackCatalog] = useState(null);
  const [rollbackLoading, setRollbackLoading] = useState(false);
  const [rollbackStatus, setRollbackStatus] = useState({ phase: "idle" });
  const [rollbackActionBusy, setRollbackActionBusy] = useState(false);
  const [rollbackSwitchStable, setRollbackSwitchStable] = useState(true);
  const [result, setResult] = useState(null);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [clock, setClock] = useState(Date.now);
  const retryAt = Math.max(Date.parse(result?.source?.retryAt || "") || 0, Date.parse(result?.release?.retryAt || "") || 0);
  const coolingDown = retryAt > clock;
  const sourceRunning = activeSourcePhases.has(sourceUpdate?.phase);
  const rollbackRunning = activeRollbackPhases.has(rollbackStatus?.phase);
  useEffect(() => {
    if (!coolingDown) return;
    const timer = setTimeout(() => setClock(Date.now()), Math.min(60000, retryAt - Date.now()));
    return () => clearTimeout(timer);
  }, [clock, coolingDown, retryAt]);
  const request = useRef(null);
  useEffect(() => {
    const controller = new AbortController();
    Promise.allSettled([
      api("/client/about", undefined, undefined, {}, { signal: controller.signal }),
      api("/client/update-channel", undefined, undefined, {}, { signal: controller.signal }),
      api("/client/source-update", undefined, undefined, {}, { signal: controller.signal }),
      api("/client/rollback", undefined, undefined, {}, { signal: controller.signal }),
    ]).then(([aboutResult, channelResult, sourceResult, rollbackResult]) => {
      if (controller.signal.aborted) return;
      if (aboutResult.status === "fulfilled") {
        setBuild(aboutResult.value);
      } else {
        setError(aboutResult.reason?.message || "");
      }
      if (channelResult.status === "fulfilled" && (channelResult.value?.channel === "beta" || channelResult.value?.channel === "stable")) {
        setChannel(channelResult.value.channel);
      }
      if (sourceResult.status === "fulfilled" && sourceResult.value?.phase) {
        setSourceUpdate(sourceResult.value);
      }
      if (rollbackResult.status === "fulfilled" && rollbackResult.value?.phase) {
        setRollbackStatus(rollbackResult.value);
      }
      setLoading(false);
    });
    return () => { controller.abort(); request.current?.abort(); };
  }, []);
  useEffect(() => {
    if (!sourceRunning) return;
    let active = true;
    const timer = setInterval(async () => {
      try {
        const next = await api("/client/source-update");
        if (active && next?.phase) setSourceUpdate(next);
      } catch {
        // Transient disconnect while applying or restarting is expected.
      }
    }, 1500);
    return () => { active = false; clearInterval(timer); };
  }, [sourceRunning]);
  useEffect(() => {
    if (!rollbackRunning) return;
    let active = true;
    const timer = setInterval(async () => {
      try {
        const next = await api("/client/rollback");
        if (active && next?.phase) setRollbackStatus(next);
      } catch {
        // Transient disconnect while applying or restarting is expected.
      }
    }, 1200);
    return () => { active = false; clearInterval(timer); };
  }, [rollbackRunning]);
  const loadRollbackTargets = async () => {
    if (rollbackLoading || channel !== "beta") return;
    setRollbackLoading(true);
    setError("");
    try {
      const next = await api("/client/rollback/targets");
      setRollbackCatalog(next);
    } catch (e) {
      setError(e.message || tr("读取可回滚版本失败，请重试。"));
    } finally {
      setRollbackLoading(false);
    }
  };
  const startRollback = async (payload) => {
    if (rollbackRunning || sourceRunning || rollbackActionBusy || channel !== "beta") return;
    setRollbackActionBusy(true);
    setError("");
    try {
      const next = await api("/client/rollback", payload);
      if (next?.phase) setRollbackStatus(next);
    } catch (e) {
      setError(e.message || tr("启动版本回滚失败，请重试。"));
    } finally {
      setRollbackActionBusy(false);
    }
  };
  const cancelRollback = async () => {
    if (rollbackActionBusy) return;
    setRollbackActionBusy(true);
    try {
      const next = await api("/client/rollback/cancel", {});
      if (next?.phase) setRollbackStatus(next);
    } catch (e) {
      setError(e.message || tr("取消版本回滚失败，请重试。"));
    } finally {
      setRollbackActionBusy(false);
    }
  };
  const applyRollback = async () => {
    if (rollbackActionBusy || rollbackStatus?.phase !== "ready") return;
    setRollbackActionBusy(true);
    setError("");
    try {
      const next = await api("/client/rollback/apply", {});
      if (next?.phase) setRollbackStatus(next);
    } catch (e) {
      setError(e.message || tr("应用版本回滚失败，请重试。"));
    } finally {
      setRollbackActionBusy(false);
    }
  };
  const startSourceBuild = async () => {
    if (sourceRunning || rollbackRunning || sourceActionBusy) return;
    setSourceActionBusy(true);
    setError("");
    try {
      const next = await api("/client/source-update", {});
      if (next?.phase) setSourceUpdate(next);
    } catch (e) {
      setError(e.message || tr("启动源码打包升级失败，请重试。"));
    } finally {
      setSourceActionBusy(false);
    }
  };
  const cancelSourceBuild = async () => {
    if (sourceActionBusy) return;
    setSourceActionBusy(true);
    try {
      const next = await api("/client/source-update/cancel", {});
      if (next?.phase) setSourceUpdate(next);
    } catch (e) {
      setError(e.message || tr("取消源码打包失败，请重试。"));
    } finally {
      setSourceActionBusy(false);
    }
  };
  const applySourceBuild = async () => {
    if (sourceActionBusy || sourceUpdate?.phase !== "ready") return;
    setSourceActionBusy(true);
    setError("");
    try {
      const next = await api("/client/source-update/apply", {});
      if (next?.phase) setSourceUpdate(next);
    } catch (e) {
      setError(e.message || tr("应用源码打包更新失败，请重试。"));
    } finally {
      setSourceActionBusy(false);
    }
  };
  const toggleBetaChannel = async (enabled) => {
    const nextChannel = enabled ? "beta" : "stable";
    const previous = channel;
    setChannel(nextChannel);
    setChannelSaving(true);
    setChannelFeedback("");
    setError("");
    try {
      const saved = await api("/client/update-channel", { channel: nextChannel });
      const effective = saved?.channel === "beta" ? "beta" : "stable";
      setChannel(effective);
      if (effective !== "beta") {
        setRollbackCatalog(null);
        setRollbackStatus(prev => (activeRollbackPhases.has(prev?.phase) || prev?.phase === "ready") ? prev : { phase: "idle" });
      }
      setChannelFeedback(
        effective === "beta"
          ? tr("已开启 Beta 内测通道，应用更新将包含 main 主分支预发行版本。")
          : tr("已切换回正式版通道，仅接收正式发行版本。"),
      );
      window.dispatchEvent(new CustomEvent("cage-update-channel-changed", { detail: { channel: effective } }));
    } catch (e) {
      setChannel(previous);
      setError(e.message || tr("无法保存更新通道，请重试。"));
    } finally {
      setChannelSaving(false);
    }
  };
  const handleBetaSwitchChange = (enabled) => {
    if (enabled) {
      setBetaConfirmOpen(true);
      return;
    }
    void toggleBetaChannel(false);
  };
  const confirmEnableBeta = () => {
    setBetaConfirmOpen(false);
    void toggleBetaChannel(true);
  };
  const check = async () => {
    if (request.current || retryAt > Date.now()) return;
    const controller = new AbortController();
    request.current = controller;
    setBusy(true); setError(""); setResult(null);
    try {
      const next = await api("/client/about", {}, undefined, {}, { signal: controller.signal });
      setBuild(next.build); setResult(next); setClock(Date.now());
      if (appUpdates?.available && !activeAppUpdatePhases.has(appUpdates.state?.phase)) {
        void appUpdates.run("check");
      }
    } catch (error) { if (!controller.signal.aborted) setError(error.message); }
    finally {
      request.current = null;
      if (!controller.signal.aborted) setBusy(false);
    }
  };
  const showSourceUpgradeControls = channel === "beta" && (
    result?.source?.status === "available" ||
    result?.source?.status === "diverged" ||
    sourceUpdate?.phase !== "idle"
  );
  const showRollbackSection = channel === "beta" || rollbackRunning || rollbackStatus?.phase === "ready";
  const appState = appUpdates?.state;
  const appUpdateBusy = activeAppUpdatePhases.has(appState?.phase);
  const canInstallPublished = Boolean(
    appUpdates?.available &&
    appState?.latestVersion &&
    ["available", "ready", "failed", ...activeAppUpdatePhases].includes(appState?.phase)
  );
  return <section className="about-settings" aria-label={tr("关于 Cage")}>
    <div className="section-title"><h3>{tr("关于")}</h3><p>{tr("Cage 的版本与更新信息")}</p></div>
    <dl className="about-build">
      <div><dt>{tr("软件版本")}</dt><dd>{loading ? tr("正在读取…") : build?.version || tr("未知")}</dd></div>
      <div><dt>{tr("构建提交")}</dt><dd>{build?.commit ? <code title={build.commit}>{build.commit.slice(0, 12)}</code> : loading ? tr("正在读取…") : tr("未记录")}</dd></div>
    </dl>
    {build?.modified && <p className="footnote">{tr("此构建包含未提交的修改，提交核对仅反映已记录的提交。")}</p>}
    <div className="about-channel">
      <label className="toggle-row">
        <span>
          <strong>{tr("Beta 内测更新")}</strong>
          <small>{tr("开启后接收基于 GitHub 主分支自动打包签名的 main 预发行版本；关闭后回到正式版通道，并在下次正式版发布时自动切换回正式版。")}</small>
        </span>
        <input
          role="switch"
          type="checkbox"
          aria-label={tr("Beta 内测更新")}
          checked={channel === "beta"}
          disabled={loading || channelSaving}
          onChange={event => handleBetaSwitchChange(event.target.checked)}
        />
      </label>
      {channelFeedback && <p className="footnote" role="status">{channelFeedback}</p>}
    </div>
    <div className="about-check-actions">
      <button className="secondary-button" onClick={check} disabled={busy || coolingDown}>
        {busy ? <LoaderCircle size={15} className="spin" /> : <RefreshCw size={15} />}
        {busy ? tr("正在检查…") : coolingDown ? tr("等待重试") : tr("检测更新")}
      </button>
      {result?.checkedAt && <span className="footnote">{tr("检查时间：")}{new Date(result.checkedAt).toLocaleString(activeInterfaceLanguage())}</span>}
    </div>
    <p className="footnote">{tr("优先通过主机网络与系统代理检查主分支提交和最新发行版，包含预发行版；主机连接失败时尝试 Cage 所选代理。检查后可前往发布页下载。")}</p>
    {busy && <p role="status">{tr("正在核对源码提交与发行版…")}</p>}
    {error && <p className="error-message" role="alert">{localizeBackendMessage(error, tr)}</p>}
    <div className="about-results" aria-live="polite" aria-busy={busy || sourceRunning}>
      <CheckResult label={tr("源码更新")} item={result?.source} source onError={setError}>
        {showSourceUpgradeControls && <div className="about-source-upgrade">
          <div className="about-upgrade-actions">
            {sourceRunning ? <>
              <button type="button" className="secondary-button" disabled>
                <LoaderCircle size={15} className="spin" />
                {tr("正在同步并打包…")}
              </button>
              {sourceUpdate.phase !== "applying" && <button type="button" className="secondary-button" onClick={cancelSourceBuild} disabled={sourceActionBusy}>
                <X size={15} />
                {tr("取消打包")}
              </button>}
            </> : sourceUpdate.phase === "ready" ? <>
              {sourceUpdate.platform !== "linux" && <button type="button" className="primary-button" onClick={applySourceBuild} disabled={sourceActionBusy}>
                <ArrowDownToLine size={15} />
                {sourceUpdate.inPlace ? tr("替换 Cage 程序并重启") : tr("安装独立 Beta 副本并打开")}
              </button>}
              <button type="button" className="secondary-button" onClick={startSourceBuild} disabled={sourceActionBusy || rollbackRunning}>
                <Hammer size={15} />
                {tr("重新拉取并打包")}
              </button>
            </> : <button type="button" className="primary-button" onClick={startSourceBuild} disabled={sourceActionBusy || rollbackRunning}>
              <Hammer size={15} />
              {tr("同步 main 源码并打包升级")}
            </button>}
          </div>
          <p className="footnote">{tr("仅升级 Cage 程序本体，不会修改用户配置文件、设置、插件与虚拟机数据。")}</p>
          {sourceUpdate.message && <p className="footnote" role="status">{sourceUpdate.message}</p>}
          {sourceUpdate.error && <p className="error-message" role="alert">{sourceUpdate.error}</p>}
          {sourceUpdate.installCommand && <p className="about-result-detail"><code>{sourceUpdate.installCommand}</code></p>}
          {sourceUpdate.logs?.length > 0 && <details className="about-source-logs">
            <summary>{tr("查看打包日志")}</summary>
            <pre>{sourceUpdate.logs.join("\n")}</pre>
          </details>}
        </div>}
      </CheckResult>
      <CheckResult label={tr("发行版更新（含预发行）")} item={result?.release} onError={setError}>
        {canInstallPublished && <div className="about-upgrade-actions">
          <button type="button" className="primary-button" disabled={appUpdateBusy || appUpdates?.coolingDown} onClick={() => void appUpdates.run("install")}>
            {appUpdateBusy ? <LoaderCircle size={15} className="spin" /> : <ArrowDownToLine size={15} />}
            {appState.phase === "ready" ? tr("安装已下载的更新") : appUpdateBusy ? tr("正在准备更新") : tr("立即下载并更新")}
          </button>
        </div>}
      </CheckResult>
      {showRollbackSection && <section className="about-result about-rollback" aria-label={tr("版本回滚")}>
        <h4>{tr("版本回滚")}</h4>
        <p className="footnote">{tr("支持回滚到上一个正式版及这之间的预发行版或主分支提交；仅替换 Cage 程序本体，不会修改用户配置文件、设置、插件与虚拟机数据。")}</p>
        <div className="about-upgrade-actions">
          <button type="button" className="secondary-button" onClick={loadRollbackTargets} disabled={rollbackLoading || rollbackRunning || sourceRunning || channel !== "beta"}>
            {rollbackLoading ? <LoaderCircle size={15} className="spin" /> : <History size={15} />}
            {rollbackLoading ? tr("正在读取可回滚版本…") : tr("检查可回滚版本")}
          </button>
        </div>
        {rollbackCatalog && <div className="about-rollback-catalog">
          {rollbackCatalog.error ? (
            <p className="error-message" role="alert">{localizeBackendMessage(rollbackCatalog.error, tr)}</p>
          ) : (!rollbackCatalog.releases?.length && !rollbackCatalog.commits?.length) ? (
            <p className="footnote">{tr("当前没有可回滚到上一个正式版或中间版本的可选目标。")}</p>
          ) : <>
            {rollbackCatalog.floorVersion && (
              <p className="about-result-detail">
                {tr("可回滚范围：上一个正式版")}{" "}<code>v{rollbackCatalog.floorVersion}</code>{" "}{tr("至当前版本")}
              </p>
            )}
            {rollbackCatalog.releases?.length > 0 && <div className="about-rollback-group">
              <p className="footnote">{tr("官方发行版（下载并验证签名包）")}</p>
              {channel === "beta" && rollbackCatalog.releases.some(item => !item.prerelease) && (
                <label className="about-rollback-option check-line">
                  <input
                    type="checkbox"
                    checked={rollbackSwitchStable}
                    disabled={rollbackRunning}
                    onChange={event => setRollbackSwitchStable(event.target.checked)}
                  />
                  <span>{tr("回滚到正式版后同时关闭 Beta 内测更新通道")}</span>
                </label>
              )}
              <ul className="about-rollback-list">
                {rollbackCatalog.releases.map(item => (
                  <li key={item.id} className="about-rollback-item">
                    <div className="about-rollback-meta">
                      <strong>v{item.version}</strong>
                      <span className="about-rollback-tag">
                        {item.isFloor ? tr("上一个正式版") : item.prerelease ? tr("预发行版") : tr("正式版")}
                      </span>
                      {item.publishedAt && <span className="footnote">{new Date(item.publishedAt).toLocaleDateString(activeInterfaceLanguage())}</span>}
                    </div>
                    <button
                      type="button"
                      className="secondary-button"
                      disabled={rollbackRunning || sourceRunning || rollbackActionBusy}
                      onClick={() => void startRollback({
                        kind: "release",
                        version: item.version,
                        switchToStable: !item.prerelease && rollbackSwitchStable,
                      })}
                    >
                      <RotateCcw size={14} />
                      {tr("回滚到此版本")}
                    </button>
                  </li>
                ))}
              </ul>
            </div>}
            {rollbackCatalog.commits?.length > 0 && <details className="about-source-logs about-rollback-commits">
              <summary>{tr("查看之间的主分支提交")} ({rollbackCatalog.commits.length})</summary>
              <ul className="about-rollback-list">
                {rollbackCatalog.commits.map(item => (
                  <li key={item.id} className="about-rollback-item">
                    <div className="about-rollback-commit-meta">
                      <div className="about-rollback-commit-head">
                        <code title={item.commit}>{item.commit.slice(0, 12)}</code>
                        {item.publishedAt && <span className="footnote">{new Date(item.publishedAt).toLocaleDateString(activeInterfaceLanguage())}</span>}
                      </div>
                      {item.title && <span className="about-rollback-title">{item.title}</span>}
                    </div>
                    <button
                      type="button"
                      className="secondary-button"
                      disabled={rollbackRunning || sourceRunning || rollbackActionBusy}
                      onClick={() => void startRollback({ kind: "commit", commit: item.commit })}
                    >
                      <Hammer size={14} />
                      {tr("回滚到此提交")}
                    </button>
                  </li>
                ))}
              </ul>
            </details>}
            {rollbackCatalog.sourceNotice && <p className="footnote">{rollbackCatalog.sourceNotice}</p>}
          </>}
        </div>}
        {rollbackStatus?.phase && rollbackStatus.phase !== "idle" && <div className="about-source-upgrade">
          <div className="about-upgrade-actions">
            {rollbackRunning ? <>
              <button type="button" className="secondary-button" disabled>
                <LoaderCircle size={15} className="spin" />
                {rollbackStatus.phase === "downloading" && rollbackStatus.totalBytes > 0
                  ? `${tr("正在准备回滚…")} ${Math.min(100, Math.floor((rollbackStatus.receivedBytes || 0) / rollbackStatus.totalBytes * 100))}%`
                  : tr("正在准备回滚…")}
              </button>
              {rollbackStatus.phase !== "applying" && <button type="button" className="secondary-button" onClick={cancelRollback} disabled={rollbackActionBusy}>
                <X size={15} />
                {tr("取消回滚")}
              </button>}
            </> : rollbackStatus.phase === "ready" ? <>
              {rollbackStatus.platform !== "linux" && <button type="button" className="primary-button" onClick={applyRollback} disabled={rollbackActionBusy}>
                <RotateCcw size={15} />
                {rollbackStatus.inPlace ? tr("确认回滚并重启") : tr("安装独立回滚副本并打开")}
              </button>}
              <button type="button" className="secondary-button" onClick={cancelRollback} disabled={rollbackActionBusy}>
                <X size={15} />
                {tr("取消回滚")}
              </button>
            </> : null}
          </div>
          {rollbackStatus.message && <p className="footnote" role="status">{rollbackStatus.message}</p>}
          {rollbackStatus.error && <p className="error-message" role="alert">{rollbackStatus.error}</p>}
          {rollbackStatus.installCommand && <p className="about-result-detail"><code>{rollbackStatus.installCommand}</code></p>}
          {rollbackStatus.logs?.length > 0 && <details className="about-source-logs">
            <summary>{tr("查看回滚日志")}</summary>
            <pre>{rollbackStatus.logs.join("\n")}</pre>
          </details>}
        </div>}
      </section>}
    </div>
    {betaConfirmOpen && <Modal
      title={tr("开启 Beta 内测更新前请确认风险")}
      onClose={() => setBetaConfirmOpen(false)}
      footer={<>
        <button type="button" onClick={() => setBetaConfirmOpen(false)}>{tr("取消")}</button>
        <button type="button" className="primary" disabled={channelSaving} onClick={confirmEnableBeta}>{tr("确认风险并开启")}</button>
      </>}
    >
      <div className="modal-body about-beta-warning">
        <p className="about-beta-warning-lead">
          <AlertTriangle size={17} aria-hidden="true" />
          <span>{tr("开启后，Cage 将接入基于 GitHub main 主分支构建的内测预发行通道，并解锁源码手动打包升级与版本回滚功能。继续前请了解以下风险与注意事项：")}</span>
        </p>
        <ul className="about-beta-risk-list">
          <li>{tr("功能与稳定性风险：main 主分支包含尚未经过正式版完整回归验证的新特性与底层改动，可能出现崩溃、异常断连或界面兼容问题，不建议在关键生产任务中直接升级。")}</li>
          <li>{tr("本机源码打包依赖：当尚无对应签名预发行包时，手动源码升级或回滚到中间提交需要本机安装构建工具链（如 Git、Go、Node.js 等），且 macOS 官方签名版会安装为独立副本以保护开发者签名。")}</li>
          <li>{tr("配置与数据安全：内测升级与版本回滚仅替换 Cage 程序本体，不会修改 ~/.claude-cage 下的配置文件、账户、插件与虚拟机数据；但仍建议升级前保存正在进行的工作并备份重要项目。")}</li>
          <li>{tr("随时退出与回滚：若遇到异常，可在「版本回滚」中一键回滚至上一个正式版或中间版本，或关闭开关切回正式版通道。")}</li>
        </ul>
      </div>
    </Modal>}
  </section>;
}

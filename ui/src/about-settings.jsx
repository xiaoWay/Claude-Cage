import React, { useEffect, useRef, useState } from "react";
import { ExternalLink, LoaderCircle, RefreshCw } from "lucide-react";
import { api, native, nativeAvailable } from "./api";
import "./about-settings.css";
import { activeInterfaceLanguage, useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";

const repository = "https://github.com/Lee-xeo/Claude-Cage";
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

function CheckResult({ label, item, source, onError }) {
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
  </section>;
}

export function AboutSettings() {
  const tr = useTranslation();
  const [build, setBuild] = useState(null);
  const [channel, setChannel] = useState("stable");
  const [channelSaving, setChannelSaving] = useState(false);
  const [channelFeedback, setChannelFeedback] = useState("");
  const [result, setResult] = useState(null);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [clock, setClock] = useState(Date.now);
  const retryAt = Math.max(Date.parse(result?.source?.retryAt || "") || 0, Date.parse(result?.release?.retryAt || "") || 0);
  const coolingDown = retryAt > clock;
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
    ]).then(([aboutResult, channelResult]) => {
      if (controller.signal.aborted) return;
      if (aboutResult.status === "fulfilled") {
        setBuild(aboutResult.value);
      } else {
        setError(aboutResult.reason?.message || "");
      }
      if (channelResult.status === "fulfilled" && (channelResult.value?.channel === "beta" || channelResult.value?.channel === "stable")) {
        setChannel(channelResult.value.channel);
      }
      setLoading(false);
    });
    return () => { controller.abort(); request.current?.abort(); };
  }, []);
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
  const check = async () => {
    if (request.current || retryAt > Date.now()) return;
    const controller = new AbortController();
    request.current = controller;
    setBusy(true); setError(""); setResult(null);
    try {
      const next = await api("/client/about", {}, undefined, {}, { signal: controller.signal });
      setBuild(next.build); setResult(next); setClock(Date.now());
    } catch (error) { if (!controller.signal.aborted) setError(error.message); }
    finally {
      request.current = null;
      if (!controller.signal.aborted) setBusy(false);
    }
  };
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
          onChange={event => void toggleBetaChannel(event.target.checked)}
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
    <div className="about-results" aria-live="polite" aria-busy={busy}>
      <CheckResult label={tr("源码更新")} item={result?.source} source onError={setError} />
      <CheckResult label={tr("发行版更新（含预发行）")} item={result?.release} onError={setError} />
    </div>
  </section>;
}

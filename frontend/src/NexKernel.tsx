// NexBrowser kernel ("nexcore"): settings card, profile-drawer pane,
// missing-kernel notice and the command-line preview.
import React, { useEffect, useState } from 'react';
import { api, onEvent, Profile } from './api';
import { Field, Icon, Segmented, SelectField, useConfirm, useToast } from './ui';
import { Row, Sw } from './FpControls';
import { fmtBytes } from './Transfers';

export type NexProgress = { running: boolean; coreType: string; major: string; stage: string; pct: number; done: number; total: number; mirror?: string; error?: string };
export type NexRow = { major: string; core_type: string; installed: boolean; dir?: string; exe_path?: string; real_version?: string; size_bytes?: number; available?: boolean; mandatory?: boolean; outdated?: boolean; note?: string; inUse?: boolean };
export type NexState = { runtime: string; runtimeAuto: boolean; channel: string; major: string; active: string; version: string; kernels: NexRow[] | null; belowLine: boolean; line?: string; online: boolean; error?: string; progress: NexProgress };

/** Live NexBrowser kernel state (local list, plus the manifest after refresh()). */
export function useNexState() {
  const [st, setSt] = useState<NexState | null>(null);
  const [busy, setBusy] = useState(false);
  const online = React.useRef(false);
  useEffect(() => { online.current = !!st?.online; }, [st?.online]);
  // keeps the manifest rows once they were read
  const load = () => online.current ? refresh() : (api as any).NexKernelState().then(setSt).catch(() => {});
  const refresh = async () => { setBusy(true); try { setSt(await (api as any).NexKernelRefresh()); } catch { /* offline */ } finally { setBusy(false); } };
  useEffect(() => {
    load();
    return onEvent('nex:kernel', (p: NexProgress) => {
      setSt(s => s ? { ...s, progress: p } : s);
      if (!p.running) refresh();
    });
  }, []);
  return { st, setSt, busy, load, refresh };
}

export const nexLabel = (st: NexState | null) => !st ? '检测中…' : st.active ? `NexCore ${st.active}` : '未安装';

const STAGE: Record<string, string> = { downloading: '下载中', extracting: '解压中', installing: '替换目录', done: '已完成', error: '失败', cancelled: '已取消' };

/** One kernel row's state pill. */
const Pill: React.FC<{ k: NexRow; active: boolean }> = ({ k, active }) => {
  if (k.installed && k.note && !k.real_version) return <span className="badge warn"><span className="d" />目录版本不可信</span>;
  if (k.installed && active) return <span className="badge ok"><span className="d" />使用中</span>;
  if (k.installed && k.outdated) return <span className="badge warn"><span className="d" />可升级</span>;
  if (k.installed) return <span className="badge ok"><span className="d" />已安装</span>;
  return <span className="badge unknown"><span className="d" />可下载</span>;
};

/** 设置 → NexBrowser 内核 */
export const NexKernelCard: React.FC<{ s: any; apply: (patch: any) => Promise<void>; index?: number }> = ({ s, apply, index = 1 }) => {
  const { st, setSt, busy, load, refresh } = useNexState();
  const toast = useToast();
  const confirm = useConfirm();
  const [ch, setCh] = useState<string>(s.nexChannel === 'nexcore' ? 'nexcore' : 'chrome');
  useEffect(() => { refresh(); }, []);
  const p = st?.progress;
  const rows = (st?.kernels || []).filter(k => k.core_type === ch);
  const installed = rows.filter(k => k.installed);
  const save = async (patch: any) => { await apply(patch); await load(); };
  const download = async (major: string) => {
    try { const pr = await (api as any).NexKernelDownload(ch, major); setSt(s => s ? { ...s, progress: pr } : s); toast(`开始下载 ${ch === 'nexcore' ? 'NexCore' : 'Chrome'} ${major} 内核`); }
    catch (e: any) { toast(String(e?.message || e), 'error'); }
  };
  const del = async (k: NexRow) => {
    if (!(await confirm({ title: `卸载内核 ${k.major}？`, body: `将删除 ${k.dir}。NexBrowser 自己的环境如果也在用这个目录，也需要重新下载。`, ok: '卸载', danger: true }))) return;
    try { await (api as any).NexKernelDelete(ch, k.major); toast('已卸载'); refresh(); } catch (e: any) { toast(String(e?.message || e), 'error'); }
  };
  const pick = async () => { const d = await (api as any).NexChooseRuntime(); if (d) await save({ nexRuntime: d }); refresh(); };
  const majors = installed.map(k => k.major);
  return (
    <div id="nex-card" className="panel pad setting-card spot rise nex-card" style={{ ['--i' as any]: index }}>
      <div className="head"><span className="ic"><Icon.bolt /></span><div><h4>NexBrowser 内核</h4><span>Windows / macOS 桌面环境可选，指纹全部由内核命令行开关实现，不注入页面脚本</span></div>
        <span className={`badge ${st?.active ? (st.belowLine ? 'warn' : 'ok') : 'unknown'}`} style={{ marginLeft: 'auto' }}><span className="d" />{st?.active ? `${st.version || st.active}${st.belowLine ? ' · 低于强制线' : ''}` : '未安装'}</span>
      </div>

      <Field label="nex-runtime 目录" hint={st?.runtimeAuto ? `自动：${st?.runtime || ''}（已装 NexBrowser 时直接复用它的内核）` : '包含 core-libs / nexcore-libs 的目录'}>
        <div className="row">
          <input type="text" value={s.nexRuntime || ''} placeholder={st?.runtime || '留空自动检测'} onChange={e => save({ nexRuntime: e.target.value })} />
          <button className="btn" style={{ flex: 'none' }} onClick={pick}><Icon.folder s={15} /> 浏览</button>
          {s.nexRuntime && <button className="btn ghost" style={{ flex: 'none' }} onClick={() => save({ nexRuntime: '' })}><Icon.refresh s={14} /> 自动检测</button>}
        </div>
      </Field>

      <div className="nex-bar">
        <Segmented className="compact" value={ch} onChange={v => { setCh(v); save({ nexChannel: v === 'nexcore' ? 'nexcore' : '' }); }} items={[['chrome', 'Chrome 通道'], ['nexcore', 'NexCore 特调']]} />
        <button className="btn sm ghost" disabled={busy} onClick={refresh}><Icon.refresh s={13} /> {busy ? '读取清单…' : '检查更新'}</button>
        {st && !st.online && !busy && <span className="sub" style={{ margin: 0 }}>官方清单暂时连不上，只显示本地内核</span>}
      </div>

      {p?.running && p.coreType !== ch && <div className="notice nex-note"><Icon.download s={14} /><span className="grow">正在下载 {p.coreType === 'nexcore' ? 'NexCore 特调' : 'Chrome 通道'} {p.major}（{STAGE[p.stage] || p.stage} {Math.round(p.pct || 0)}%），一次只下载一个内核，完成后再下载这里的版本。</span><button className="btn sm ghost" onClick={() => (api as any).NexKernelCancel()}>取消</button></div>}
      {st?.belowLine && st.line && <div className="notice warn"><Icon.alert /><span className="grow">当前内核 {st.active} 低于官方强制最低版本 {st.line}，建议升级。</span></div>}

      <div className="nex-list">
        {rows.length === 0 && <div className="sub" style={{ padding: '10px 2px' }}>{busy ? '正在读取…' : '这个通道还没有内核。点「检查更新」读取官方清单后可一键下载。'}</div>}
        {rows.map(k => {
          const mine = p?.running && p.major === k.major && p.coreType === ch;
          return <div key={k.core_type + k.major} className={`nex-row ${k.installed ? 'on' : ''}`}>
            <b className="num">{k.major}</b>
            <div className="nex-meta">
              <span className="mono">{k.real_version || (k.installed ? '—' : '官方清单')}</span>
              <small>{k.installed ? `${fmtBytes(k.size_bytes || 0)}${k.mandatory ? ' · 强制线' : ''}` : k.mandatory ? '强制最低版本' : '可选版本'}</small>
            </div>
            <Pill k={k} active={k.installed && st?.active === k.major && st?.channel === ch} />
            <div className="nex-act">
              {mine ? <button className="btn sm ghost" onClick={() => (api as any).NexKernelCancel()}>取消</button>
                : !k.installed ? <button className="btn sm primary" disabled={!!p?.running || !k.available} title={p?.running ? `正在下载 ${p.coreType === 'nexcore' ? 'NexCore' : 'Chrome'} ${p.major}，完成后再试` : !k.available ? '官方清单里没有这个版本' : ''} onClick={() => download(k.major)}><Icon.download s={13} /> 下载</button>
                  : <button className="btn sm ghost" disabled={!!k.inUse} title={k.inUse ? '有环境正在用这个内核，关闭后再卸载' : ''} onClick={() => del(k)}><Icon.trash s={13} /> 卸载</button>}
            </div>
            {mine && <div className="nex-prog">
              <div className="env-bar"><i style={{ width: `${Math.max(1, p!.pct || 0)}%` }} /></div>
              <div className="env-meta num"><span>{STAGE[p!.stage] || p!.stage}{p!.stage === 'downloading' && p!.total ? ` · ${fmtBytes(p!.done)} / ${fmtBytes(p!.total)}` : ''}</span><span>{p!.mirror || ''}</span></div>
            </div>}
          </div>;
        })}
      </div>
      {p && !p.running && p.stage === 'error' && <div className="notice bad"><Icon.alert /><span className="grow">下载 {p.major} 失败：{p.error}（已保留旧版本）</span></div>}

      <div className="grid2" style={{ marginTop: 12 }}>
        <Field label="新环境使用的版本"><SelectField value={s.nexMajor || ''} onChange={v => save({ nexMajor: v })} options={[['', `最新已安装${majors[0] ? `（${majors[0]}）` : ''}`] as [string, string], ...majors.map(m => [m, `固定 ${m}`] as [string, string])]} /></Field>
        <Field label="默认搜索引擎" hint="低于 136 的内核自动不传"><SelectField value={s.nexSearchEngine || ''} onChange={v => save({ nexSearchEngine: v })} options={[['', '不设置'], ['google', 'Google'], ['bing', 'Bing'], ['duckduckgo', 'DuckDuckGo'], ['yahoo', 'Yahoo']]} /></Field>
      </div>
      <div className="fprows">
        <Row title="GPU 串带驱动号" hint={s.nexDriverVer ? '如 …, D3D11-31.0.22011.1008)。较新的真实 Chrome 一般不带，开启前建议先在检测站对照' : '如 …, D3D11)，与较新的真实 Chrome 一致（推荐）'} onClick={() => save({ nexDriverVer: !s.nexDriverVer })}
          control={<Sw on={!!s.nexDriverVer} onChange={v => save({ nexDriverVer: v })} />} />
      </div>
      <div className="sub" style={{ marginTop: 10 }}>内核从 NexBrowser 官方更新清单下载（.net / .cn 双镜像自动选优，失败自动回滚）。内核版权归 NexBrowser 所有，请在你的授权范围内使用。</div>
    </div>
  );
};

/** Kernel chip + notice shown in the profile drawer when NexCore is chosen. */
export const NexKernelInfo: React.FC = () => {
  const { st } = useNexState();
  return <>
    <div className="sub" style={{ margin: '-4px 0 12px' }}>用 NexBrowser 定制内核启动：UA、Client Hints、显卡、屏幕、时区、语言、噪声都由内核命令行开关实现，不注入页面脚本。只支持 Windows / macOS 桌面和笔记本。</div>
    {st && !st.active && <div className="notice warn"><Icon.alert /><span className="grow">还没有 NexBrowser 内核：到「设置 → NexBrowser 内核」一键下载，或选择已安装 NexBrowser 的 nex-runtime 目录。</span></div>}
    {st?.belowLine && <div className="notice warn"><Icon.alert /><span className="grow">内核 {st.active} 低于官方强制最低版本 {st.line}，建议在设置里升级。</span></div>}
  </>;
};

export const NexVersionChip: React.FC = () => {
  const { st } = useNexState();
  return <span className={`ff-vchip nex-vchip ${st && !st.active ? 'miss' : ''}`} title={st?.runtime || ''}>{nexLabel(st)}</span>;
};

type FP = Record<string, any>;

/** NexCore-only fingerprint rows (指纹配置 tab). */
export const NexFpPane: React.FC<{ fp: FP; setFP: (p: FP) => void }> = ({ fp, setFP }) => {
  const [gpus, setGpus] = useState<{ vendor: string; renderer: string; model: string; pci: string; year: number }[]>([]);
  useEffect(() => { (api as any).NexGPUs().then((x: any) => setGpus(x || [])).catch(() => {}); }, []);
  const win = fp.os !== 'macos';
  const custom = fp.nexUaMode === 'custom';
  const gpuOpts: [string, string][] = gpus.map(g => [g.renderer, `${g.model.replace(/^(NVIDIA|AMD) /, '')} · ${g.pci || '—'}${g.year ? ` · ${g.year}` : ''}`]);
  if (fp.webglRenderer && !gpus.some(g => g.renderer === fp.webglRenderer)) gpuOpts.unshift([fp.webglRenderer, '当前：' + fp.webglRenderer.replace(/^ANGLE \(([^,]+),\s*/, '').split(' Direct3D')[0]]);
  const onGpu = (r: string) => { const g = gpus.find(x => x.renderer === r); setFP({ webglRenderer: r, ...(g ? { webglVendor: g.vendor } : {}) }); };
  return <div className="nex-pane">
    <div className="section-title">NexBrowser 内核</div>
    <div className="fprows">
      <Row title="UA 来源" hint={custom ? '用 --user-agent 覆盖 UA；Client Hints 仍由内核按版本生成，两者可能不一致' : '内核按版本自动生成 UA，与 sec-ch-ua / userAgentData 一致（推荐）'}
        control={<Segmented className="compact" value={custom ? 'custom' : ''} onChange={v => setFP({ nexUaMode: v })} items={[['', '内核生成'], ['custom', '自定义']]} />} />
    </div>
    {win && gpus.length > 0 && <Field label={`显卡（内核实测池 ${gpus.length} 条）`} hint="型号 · PCI ID · 发售年；屏幕会按显卡年代约束"><SelectField value={fp.webglRenderer || ''} onChange={onGpu} options={gpuOpts} /></Field>}
    <div className="grid2">
      <Field label="存储配额（GB）" hint="navigator.storage.estimate()；0 = 按种子生成"><input type="number" min={0} max={2048} value={fp.nexStorageQuota || 0} onChange={e => setFP({ nexStorageQuota: Math.max(0, Math.round(+e.target.value || 0)) })} /></Field>
      {win && <Field label="任务栏高度（px）" hint="影响 screen.availHeight；0 = 48"><input type="number" min={0} max={200} value={fp.nexTaskbarHeight || 0} onChange={e => setFP({ nexTaskbarHeight: Math.max(0, Math.round(+e.target.value || 0)) })} /></Field>}
    </div>
    {win && <div className="fprows">
      <Row title="Windows 语音列表 (SAPI)" hint="speechSynthesis 返回 Windows 自带语音" onClick={() => setFP({ nexSapiVoices: fp.nexSapiVoices === false })}
        control={<Sw on={fp.nexSapiVoices !== false} onChange={v => setFP({ nexSapiVoices: v })} />} />
      <Row title="Windows 字体度量" hint="文字宽度按 Windows 字体渲染计算" onClick={() => setFP({ nexFontMetrics: fp.nexFontMetrics === false })}
        control={<Sw on={fp.nexFontMetrics !== false} onChange={v => setFP({ nexFontMetrics: v })} />} />
    </div>}
    <div className="notice nex-note"><Icon.cpu /><span className="grow">此内核不支持：逐项噪声模式（噪声固定开启，由种子推导）、字体列表、媒体设备数量、经纬度、Do Not Track、端口扫描保护。时区会自动换成内核使用的旧名（如 Asia/Kolkata → Asia/Calcutta），与真实 Chrome 一致。</span></div>
  </div>;
};

/** 启动 tab: compute the exact command line without starting anything. */
export const NexArgsPreview: React.FC<{ profile: Profile }> = ({ profile }) => {
  const [args, setArgs] = useState<string[] | null>(null);
  const [err, setErr] = useState('');
  const toast = useToast();
  const run = async () => { setErr(''); try { setArgs(await (api as any).PreviewLaunchArgs(profile)); } catch (e: any) { setArgs(null); setErr(String(e?.message || e)); } };
  const copy = () => { navigator.clipboard?.writeText((args || []).map(a => /\s/.test(a) ? `"${a}"` : a).join(' ')); toast('已复制命令行'); };
  return <div className="nex-preview">
    <div className="section-title">命令行预览</div>
    <div className="nex-pbar">
      <button className="btn sm" onClick={run}><Icon.terminal s={13} /> 预览命令行</button>
      {args && <button className="btn sm ghost" onClick={copy}><Icon.copy s={13} /> 复制</button>}
      <span className="sub" style={{ margin: 0 }}>只计算不启动，按当前（未保存的）设置生成</span>
    </div>
    {err && <div className="notice warn" style={{ marginTop: 8 }}><Icon.alert /><span className="grow">{err}</span></div>}
    {args && <pre className="mono nex-args">{args.map((a, i) => <div key={i} className={a.startsWith('--fingerprint') ? 'fp' : ''}>{a}</div>)}</pre>}
  </div>;
};

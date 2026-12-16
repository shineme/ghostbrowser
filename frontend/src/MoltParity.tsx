// Moltskin parity features: 账号保险箱 + 2FA, 启动前检查, 表格导入, 新建环境模板与硬件池,
// 同步器仿真输入, 首页仪表盘, Ctrl+K 命令面板, 环境列表的账号标签.
import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { api, Profile, Proxy, Settings } from './api';
import { Icon, Field, Toggle, useToast, useConfirm, useExit, Segmented, ago, OsIcon, Latency, isRemote, isServer } from './ui';

const A = api as any;
const err = (e: any) => String(e?.message || e);

// ---------------- platforms ----------------

export type PlatformDef = { id: string; name: string; c: string; g: string };
export const PLATFORMS: PlatformDef[] = [
  { id: 'x', name: 'X', c: '#0f1419', g: '𝕏' }, { id: 'tiktok', name: 'TikTok', c: '#111111', g: '♪' }, { id: 'instagram', name: 'Instagram', c: '#d62976', g: 'IG' },
  { id: 'facebook', name: 'Facebook', c: '#1877f2', g: 'f' }, { id: 'reddit', name: 'Reddit', c: '#ff4500', g: 'R' }, { id: 'youtube', name: 'YouTube', c: '#ff0033', g: '▶' },
  { id: 'discord', name: 'Discord', c: '#5865f2', g: 'D' }, { id: 'linkedin', name: 'LinkedIn', c: '#0a66c2', g: 'in' }, { id: 'telegram', name: 'Telegram', c: '#229ed9', g: 'T' },
  { id: 'pinterest', name: 'Pinterest', c: '#e60023', g: 'P' }, { id: 'amazon', name: 'Amazon', c: '#232f3e', g: 'a' }, { id: 'tiktokshop', name: 'TikTok Shop', c: '#1f1f1f', g: 'TS' },
  { id: 'shopify', name: 'Shopify', c: '#5e8e3e', g: 'S' }, { id: 'shopee', name: 'Shopee', c: '#ee4d2d', g: 'S' }, { id: 'temu', name: 'Temu', c: '#fb7701', g: 'T' },
  { id: 'ebay', name: 'eBay', c: '#0064d2', g: 'e' }, { id: 'etsy', name: 'Etsy', c: '#f56400', g: 'E' }, { id: 'walmart', name: 'Walmart', c: '#0071ce', g: 'W' },
  { id: 'google', name: 'Google', c: '#4285f4', g: 'G' }, { id: 'outlook', name: 'Outlook', c: '#0078d4', g: 'O' }, { id: 'web', name: '其他网站', c: '#64748b', g: '⌁' },
];
export const platformOf = (id: string) => PLATFORMS.find(p => p.id === id) || PLATFORMS[PLATFORMS.length - 1];
const LOGIN_URL: Record<string, string> = { x: 'https://x.com/i/flow/login', tiktok: 'https://www.tiktok.com/login', instagram: 'https://www.instagram.com/accounts/login/', facebook: 'https://www.facebook.com/login', reddit: 'https://www.reddit.com/login', youtube: 'https://accounts.google.com/', discord: 'https://discord.com/login', linkedin: 'https://www.linkedin.com/login', telegram: 'https://web.telegram.org/', pinterest: 'https://www.pinterest.com/login/', amazon: 'https://sellercentral.amazon.com/', tiktokshop: 'https://seller.tiktokglobalshop.com/', shopify: 'https://accounts.shopify.com/', shopee: 'https://seller.shopee.cn/', temu: 'https://seller.temu.com/', ebay: 'https://signin.ebay.com/', etsy: 'https://www.etsy.com/signin', walmart: 'https://seller.walmart.com/', google: 'https://accounts.google.com/', outlook: 'https://login.live.com/' };

export const PlatGlyph: React.FC<{ id: string; s?: number }> = ({ id, s = 18 }) => {
  const p = platformOf(id);
  return <span className="plat-g" style={{ background: p.c, width: s, height: s, fontSize: s * (p.g.length > 1 ? 0.42 : 0.58) }} aria-hidden>{p.g}</span>;
};

// ---------------- vault summary (list chips) ----------------

let vaultCache: Record<string, any[]> = {};
const vaultSubs = new Set<() => void>();
export const refreshVault = () => A.VaultSummary?.().then((m: any) => { vaultCache = m || {}; vaultSubs.forEach(f => f()); }).catch(() => {});
export function useVaultSummary(): Record<string, any[]> {
  const [, tick] = useState(0);
  useEffect(() => { const f = () => tick(x => x + 1); vaultSubs.add(f); if (!Object.keys(vaultCache).length) refreshVault(); return () => { vaultSubs.delete(f); }; }, []);
  return vaultCache;
}

export const AccountChips: React.FC<{ accounts?: any[]; max?: number }> = ({ accounts, max = 2 }) => {
  if (!accounts || !accounts.length) return null;
  return <span className="acct-chips">
    {accounts.slice(0, max).map(a => { const p = platformOf(a.platform); return <span key={a.id} className="acct-chip" style={{ ['--pc' as any]: p.c }} title={`${p.name} · ${a.username}${a.hasTotp ? ' · 已绑定 2FA' : ''}`}><PlatGlyph id={a.platform} s={13} /><span className="ellip">{a.username || p.name}</span>{a.hasTotp && <i className="acct-2fa">2FA</i>}</span>; })}
    {accounts.length > max && <span className="acct-more num">+{accounts.length - max}</span>}
  </span>;
};

// ---------------- TOTP ring ----------------

const TotpCode: React.FC<{ id?: string; secret?: string }> = ({ id, secret }) => {
  const toast = useToast();
  const [c, setC] = useState<{ code: string; remaining: number; period: number } | null>(null);
  const [e, setE] = useState('');
  useEffect(() => {
    let alive = true;
    const load = () => (id ? A.VaultTOTP(id) : A.VaultTOTPPreview(secret)).then((r: any) => { if (alive) { setC(r); setE(''); } }).catch((x: any) => { if (alive) { setC(null); setE(err(x)); } });
    load();
    const t = setInterval(() => setC(cur => { if (!cur) return cur; if (cur.remaining <= 1) { load(); return cur; } return { ...cur, remaining: cur.remaining - 1 }; }), 1000);
    return () => { alive = false; clearInterval(t); };
  }, [id, secret]);
  if (e) return <span className="totp bad">{e}</span>;
  if (!c) return <span className="totp sub">…</span>;
  const pct = c.remaining / c.period;
  return <button type="button" className={`totp ${c.remaining <= 5 ? 'soon' : ''}`} title="点击复制验证码" onClick={() => { navigator.clipboard?.writeText(c.code); toast('已复制验证码'); }}>
    <svg width="18" height="18" viewBox="0 0 20 20" className="totp-ring"><circle cx="10" cy="10" r="8" /><circle cx="10" cy="10" r="8" style={{ strokeDasharray: 50.27, strokeDashoffset: 50.27 * (1 - pct) }} /></svg>
    <b className="num">{c.code.slice(0, Math.ceil(c.code.length / 2))} {c.code.slice(Math.ceil(c.code.length / 2))}</b><small className="num">{c.remaining}s</small>
  </button>;
};

// ---------------- 账号保险箱 (drawer tab) ----------------

const blank = (pid: string) => ({ id: '', profileId: pid, platform: 'x', username: '', password: '', totp: '', url: '', note: '', clearPassword: false, clearTotp: false });

export const VaultPane: React.FC<{ profileId?: string; running?: boolean }> = ({ profileId, running }) => {
  const toast = useToast();
  const ask = useConfirm();
  const [list, setList] = useState<any[] | null>(null);
  const [loadErr, setLoadErr] = useState('');
  const [edit, setEdit] = useState<any | null>(null);
  const [busy, setBusy] = useState('');
  const [shown, setShown] = useState<Record<string, string>>({});
  const [backend, setBackend] = useState('');
  const reload = useCallback(() => { if (!profileId) return; A.VaultList(profileId).then((l: any[]) => { setList(l || []); setLoadErr(''); }).catch((e: any) => { setList([]); setLoadErr(err(e)); }); }, [profileId]);
  useEffect(() => { reload(); A.VaultBackend?.().then(setBackend).catch(() => {}); }, [reload]);
  if (!profileId) return <div className="vault-empty"><Icon.key s={22} /><b>先保存环境，再添加账号</b><span className="sub">账号、密码和 2FA 密钥按环境保存在本机，并用系统密钥加密</span></div>;

  const save = async () => {
    if (!edit) return;
    setBusy('save');
    try { await A.VaultPut(edit); toast(edit.id ? '账号已更新' : '账号已保存'); setEdit(null); reload(); refreshVault(); }
    catch (e) { toast(err(e), 'bad'); } finally { setBusy(''); }
  };
  const del = async (a: any) => {
    if (!(await ask({ title: '删除这个账号？', body: `${platformOf(a.platform).name} · ${a.username}，密码和 2FA 密钥会一起删除，无法恢复。`, ok: '删除', danger: true } as any))) return;
    try { await A.VaultDelete(a.id); reload(); refreshVault(); } catch (e) { toast(err(e), 'bad'); }
  };
  const fill = async (a: any, what = '') => {
    setBusy('fill:' + a.id);
    try { const r = await A.VaultFill(profileId, a.id, what); toast(`已在 ${r.host} 填入${r.filled.map((x: string) => ({ username: '账号', password: '密码', totp: '验证码' } as any)[x]).join('、')}`); }
    catch (e) { toast(err(e), 'bad'); } finally { setBusy(''); }
  };
  const reveal = async (a: any) => {
    if (shown[a.id] != null) { setShown(s => { const n = { ...s }; delete n[a.id]; return n; }); return; }
    try { const pw = await A.VaultReveal(a.id); setShown(s => ({ ...s, [a.id]: pw })); setTimeout(() => setShown(s => { const n = { ...s }; delete n[a.id]; return n; }), 15000); } catch (e) { toast(err(e), 'bad'); }
  };

  return <div className="vault">
    <div className="vault-head">
      <div><b>账号与 2FA</b><span className="sub">只保存在本机，不随云同步 · 主密钥{backend === 'DPAPI' ? '由 Windows DPAPI 保护' : '保存在本机'}</span></div>
      {!edit && <button className="btn sm primary" onClick={() => setEdit(blank(profileId))}><Icon.plus s={13} /> 添加账号</button>}
    </div>
    {loadErr && <div className="notice bad"><Icon.alert /><span className="grow">{loadErr}</span></div>}
    {edit && <div className="vault-edit panel pad rise">
      <div className="section-title" style={{ marginTop: 0 }}>平台（点选）</div>
      <div className="plat-grid">
        {PLATFORMS.map(p => <button type="button" key={p.id} className={`plat-tile ${edit.platform === p.id ? 'on' : ''}`} style={{ ['--pc' as any]: p.c }} onClick={() => setEdit({ ...edit, platform: p.id })}><PlatGlyph id={p.id} s={18} /><span>{p.name}</span></button>)}
      </div>
      <div className="grid2">
        <Field label="登录账号 / 邮箱 / 手机"><input type="text" value={edit.username} onChange={e => setEdit({ ...edit, username: e.target.value })} placeholder="@glow_studio_us" autoFocus /></Field>
        <Field label="登录密码" hint={edit.id ? '留空保持不变' : '本地 AES-256 加密保存'}>
          <div className="row"><input type="password" value={edit.password} onChange={e => setEdit({ ...edit, password: e.target.value, clearPassword: false })} placeholder={edit.id && list?.find(x => x.id === edit.id)?.hasPassword ? '已加密保存（留空保持不变）' : '密码'} autoComplete="new-password" />
            {edit.id && list?.find(x => x.id === edit.id)?.hasPassword && <button type="button" className={`btn ghost sm ${edit.clearPassword ? 'on' : ''}`} style={{ flex: 'none' }} onClick={() => setEdit({ ...edit, clearPassword: !edit.clearPassword, password: '' })}>{edit.clearPassword ? '将清除' : '清除'}</button>}</div>
        </Field>
      </div>
      <Field label="2FA 密钥（Base32 或 otpauth:// 链接）" hint={edit.id && list?.find(x => x.id === edit.id)?.hasTotp ? '已绑定，留空保持不变' : '用于生成 6 位动态验证码，打开窗口后可一键填入'}>
        <div className="row"><input type="text" className="mono" value={edit.totp} onChange={e => setEdit({ ...edit, totp: e.target.value, clearTotp: false })} placeholder="JBSW Y3DP EHPK 3PXP" spellCheck={false} />
          {edit.totp.trim().length >= 8 && <TotpCode secret={edit.totp} />}
          {edit.id && list?.find(x => x.id === edit.id)?.hasTotp && <button type="button" className={`btn ghost sm ${edit.clearTotp ? 'on' : ''}`} style={{ flex: 'none' }} onClick={() => setEdit({ ...edit, clearTotp: !edit.clearTotp, totp: '' })}>{edit.clearTotp ? '将解绑' : '解绑'}</button>}</div>
      </Field>
      <div className="grid2">
        <Field label="登录网址（可选）" hint="填写后只会在这个网站自动填充，防钓鱼"><input type="text" value={edit.url} onChange={e => setEdit({ ...edit, url: e.target.value })} placeholder={LOGIN_URL[edit.platform] || 'https://'} /></Field>
        <Field label="备注"><input type="text" value={edit.note} onChange={e => setEdit({ ...edit, note: e.target.value })} placeholder="美区种草主号" /></Field>
      </div>
      <div className="row" style={{ justifyContent: 'flex-end', gap: 8 }}>
        <button className="btn" onClick={() => setEdit(null)}>取消</button>
        <button className="btn primary" disabled={busy === 'save'} onClick={save}><Icon.check s={14} /> {busy === 'save' ? '保存中…' : '保存账号'}</button>
      </div>
    </div>}
    {list && !list.length && !edit && !loadErr && <div className="vault-empty"><Icon.key s={22} /><b>还没有账号</b><span className="sub">保存登录账号、密码和 2FA 密钥后，打开窗口即可按拟人节奏一键填入，避免粘贴风控</span></div>}
    {list && list.map(a => { const p = platformOf(a.platform); const fb = busy === 'fill:' + a.id; return <div key={a.id} className="vault-row" style={{ ['--pc' as any]: p.c }}>
      <PlatGlyph id={a.platform} s={30} />
      <div className="vault-main">
        <div className="vault-t"><b className="ellip">{a.username || '（未填账号）'}</b><span className="sub">{p.name}{a.note ? ` · ${a.note}` : ''}</span></div>
        <div className="vault-meta">
          {a.hasPassword ? <button type="button" className="vault-pw mono" onClick={() => reveal(a)} title="查看 15 秒">{shown[a.id] != null ? shown[a.id] : '••••••••'}<Icon.lock s={11} /></button> : <span className="sub">未保存密码</span>}
          {a.hasTotp && <TotpCode id={a.id} />}
        </div>
      </div>
      <div className="vault-acts">
        <button className="btn sm primary" disabled={!running || fb} title={running ? '在当前标签页按拟人节奏填入账号、密码和验证码' : '先启动环境，打开登录页后再填入'} onClick={() => fill(a)}>{fb ? '填入中…' : '一键填入'}</button>
        {a.hasTotp && <button className="btn sm" disabled={!running || fb} title="只填 2FA 验证码" onClick={() => fill(a, 'totp')}>填验证码</button>}
        <button className="btn ghost sm icon" title="编辑" onClick={() => setEdit({ ...blank(profileId), ...a, password: '', totp: '' })}><Icon.edit s={14} /></button>
        <button className="btn ghost sm icon" title="删除" onClick={() => del(a)}><Icon.trash s={14} /></button>
      </div>
    </div>; })}
    {list && list.length > 0 && !running && <div className="sub" style={{ marginTop: 8 }}>启动环境并打开登录页后，「一键填入」会逐字输入账号和密码；有 2FA 时自动算出验证码填入。</div>}
  </div>;
};

// ---------------- 启动前检查 ----------------

const ST_IC: Record<string, React.ReactNode> = { pass: <Icon.check s={13} />, warn: <Icon.alert s={13} />, fail: <Icon.x s={13} />, unknown: <span>?</span> };

export const PreflightCard: React.FC<{ profileId: string; rev?: any; onFull?: () => void }> = ({ profileId, rev, onFull }) => {
  const [r, setR] = useState<any | null>(null);
  const [open, setOpen] = useState(false);
  const run = useCallback(() => { A.PreflightProfile(profileId).then(setR).catch(() => setR(null)); }, [profileId]);
  useEffect(run, [run, rev]);
  if (!r) return null;
  const bad = r.items.filter((x: any) => x.status !== 'pass');
  const tone = r.items.some((x: any) => x.status === 'fail') ? 'bad' : bad.length ? 'warn' : 'ok';
  return <div className={`pf-card ${tone} ${open ? 'open' : ''}`}>
    <button type="button" className="pf-head" onClick={() => setOpen(o => !o)}>
      <span className={`pf-dot ${tone}`}>{tone === 'ok' ? <Icon.check s={13} /> : <Icon.alert s={13} />}</span>
      <span className="pf-t"><b>启动前检查</b><span className="sub">{tone === 'ok' ? `${r.items.length} 项全部通过` : bad.map((x: any) => `${x.label}${x.status === 'fail' ? '异常' : '需留意'}`).join(' · ')}</span></span>
      <span className="pf-bar">{r.items.map((x: any) => <i key={x.key} className={x.status} title={x.label} />)}</span>
      <Icon.more s={14} />
    </button>
    {open && <div className="pf-list">
      {r.items.map((x: any) => <div key={x.key} className={`pf-item ${x.status}`}>
        <span className="pf-ic">{ST_IC[x.status] || ST_IC.unknown}</span>
        <span className="pf-l">{x.label}</span>
        <span className="pf-v"><span className="ellip" title={x.actual}>{x.actual || '—'}</span>{x.detail && <small>{x.detail}</small>}</span>
      </div>)}
      <div className="row" style={{ justifyContent: 'flex-end', gap: 8, marginTop: 6 }}>
        <button className="btn ghost sm" onClick={run}><Icon.refresh s={13} /> 重新检查</button>
        {onFull && <button className="btn sm" onClick={onFull}><Icon.shield s={13} /> 完整环境检测（含出口 IP）</button>}
      </div>
    </div>}
  </div>;
};

// ---------------- 表格导入 ----------------

const readB64 = (f: File) => new Promise<string>((res, rej) => { const r = new FileReader(); r.onload = () => res(String(r.result)); r.onerror = () => rej(r.error); r.readAsDataURL(f); });

export const ImportModal: React.FC<{ onClose: () => void; onDone: () => void }> = ({ onClose, onDone }) => {
  const toast = useToast();
  const [out, close] = useExit(onClose);
  const [file, setFile] = useState<{ name: string; b64: string } | null>(null);
  const [pv, setPv] = useState<any | null>(null);
  const [opt, setOpt] = useState({ kernel: '', os: '', group: '', onDuplicate: 'update' });
  const [busy, setBusy] = useState(false);
  const [res, setRes] = useState<any | null>(null);
  const [drag, setDrag] = useState(false);
  const inp = useRef<HTMLInputElement>(null);
  const pick = async (f?: File | null) => {
    if (!f) return;
    if (f.size > 50 << 20) { toast('文件太大（上限 50 MB）', 'bad'); return; }
    try { const b64 = await readB64(f); setFile({ name: f.name, b64 }); setRes(null); setPv(await A.ImportTablePreview(f.name, b64)); }
    catch (e) { toast(err(e), 'bad'); setPv(null); }
  };
  const go = async () => {
    if (!file) return;
    setBusy(true);
    try { const r = await A.ImportTable(file.name, file.b64, opt); setRes(r); onDone(); refreshVault(); toast(`导入完成：新建 ${r.created}，更新 ${r.updated}${r.failed?.length ? `，${r.failed.length} 行失败` : ''}`, r.failed?.length ? 'bad' : undefined); }
    catch (e) { toast(err(e), 'bad'); } finally { setBusy(false); }
  };
  const mapped = pv?.columns?.filter((c: any) => c.field) || [];
  return createPortal(<div className={`overlay center ${out ? 'out' : ''}`} onMouseDown={e => e.target === e.currentTarget && close()}>
    <div className="modal imp">
      <div className="dhead"><div className="glyph"><Icon.upload s={18} /></div><div><h3>表格导入环境</h3><div className="sub">Excel / CSV / JSON，支持 AdsPower、比特浏览器导出 · 单次最多 2000 行</div></div><div style={{ marginLeft: 'auto' }}><button className="btn ghost icon" onClick={() => close()}><Icon.x /></button></div></div>
      <div className="dbody">
        {!res && <>
        <div className={`imp-drop ${drag ? 'drag' : ''} ${file ? 'has' : ''}`} onClick={() => inp.current?.click()}
          onDragOver={e => { e.preventDefault(); setDrag(true); }} onDragLeave={() => setDrag(false)} onDrop={e => { e.preventDefault(); setDrag(false); pick(e.dataTransfer.files?.[0]); }}>
          <input ref={inp} type="file" accept=".xlsx,.csv,.tsv,.txt,.json" hidden onChange={e => pick(e.target.files?.[0])} />
          <Icon.upload s={22} />
          {file ? <><b>{file.name}</b><span className="sub">{pv ? `${pv.source} · ${pv.rows} 行 · 认出 ${mapped.length} 列` : '读取中…'} · 点击更换</span></> : <><b>拖入文件，或点击选择</b><span className="sub">表头可以是中文或英文：名称、外部ID(acc_id)、代理、代理类型/主机/端口/账号/密码、平台、账号、密码、2FA、分组、标签、备注、Cookie、UA、启动网址…</span></>}
        </div>
        {pv?.warn && <div className="notice warn" style={{ marginTop: 10 }}><Icon.alert /><span className="grow">{pv.warn}</span></div>}
        {pv && <>
          <div className="section-title">列识别</div>
          <div className="imp-cols">{pv.columns.map((c: any, i: number) => <span key={i} className={`imp-col ${c.field ? 'ok' : ''}`} title={c.field ? `${c.header} → ${c.label}` : '不导入这一列'}><span className="ellip">{c.header || `第 ${i + 1} 列`}</span>{c.field ? <b>→ {c.label}</b> : <small>忽略</small>}</span>)}</div>
          {pv.sample?.length > 0 && <div className="imp-sample"><table><thead><tr>{pv.columns.map((c: any, i: number) => <th key={i} className={c.field ? '' : 'dim'}>{c.label || c.header}</th>)}</tr></thead>
            <tbody>{pv.sample.map((r: string[], i: number) => <tr key={i}>{pv.columns.map((c: any, j: number) => <td key={j} className={c.field ? '' : 'dim'}>{['password', 'totp', 'proxy_pass'].includes(c.field) && r[j] ? '••••' : (r[j] || '').slice(0, 40)}</td>)}</tr>)}</tbody></table></div>}
          <div className="grid2" style={{ marginTop: 12 }}>
            <Field label="系统（表格没有系统列时）"><select value={opt.os} onChange={e => setOpt({ ...opt, os: e.target.value })}><option value="">按新建环境模板</option><option value="windows">Windows</option><option value="macos">macOS</option></select></Field>
            <Field label="内核"><select value={opt.kernel} onChange={e => setOpt({ ...opt, kernel: e.target.value })}><option value="">按设置默认</option><option value="chromium">开源内核</option><option value="nexcore">NexCore</option><option value="firefox">Firefox</option></select></Field>
          </div>
          <div className="grid2">
            <Field label="默认分组（行里没有分组时）"><input type="text" value={opt.group} onChange={e => setOpt({ ...opt, group: e.target.value })} placeholder="不分组" /></Field>
            <Field label="外部ID 已导入过" hint="按外部ID 幂等：重复导入不会产生重复环境"><Segmented className="block" value={opt.onDuplicate} onChange={v => setOpt({ ...opt, onDuplicate: v })} items={[['update', '更新原环境'], ['skip', '跳过']]} /></Field>
          </div>
        </>}
        </>}
        {res && <div className="imp-res rise">
          <div className="imp-res-n">
            <div><b className="num">{res.created}</b><span>新建</span></div><div><b className="num">{res.updated}</b><span>更新</span></div>
            <div><b className="num">{res.skipped}</b><span>跳过</span></div><div className={res.failed?.length ? 'bad' : ''}><b className="num">{res.failed?.length || 0}</b><span>失败</span></div>
            <div><b className="num">{res.accounts}</b><span>账号</span></div><div><b className="num">{res.proxies}</b><span>新代理</span></div>
          </div>
          {res.failed?.length > 0 && <div className="imp-fail">{res.failed.map((f: any) => <div key={f.row}><span className="num">第 {f.row} 行</span><b className="ellip">{f.name || '—'}</b><span className="grow">{f.error}</span></div>)}</div>}
          <div className="sub">每一行单独导入，失败的行不影响其他行；修改表格后重新导入，已导入的外部ID 会更新原环境，不会重复创建。</div>
        </div>}
      </div>
      <div className="dfoot"><div className="spacer" />
        {res ? <button className="btn primary" onClick={() => close()}>完成</button> : <><button className="btn" onClick={() => close()}>取消</button>
        <button className="btn primary" disabled={!pv || busy || !mapped.length} onClick={go}><Icon.upload s={14} /> {busy ? '导入中…' : pv ? `导入 ${Math.min(pv.rows, 2000)} 行` : '导入'}</button></>}
      </div>
    </div>
  </div>, document.body);
};

// ---------------- 新建环境模板 + 硬件池 (settings card) ----------------

export const NewTplCard: React.FC<{ s: Settings; set: (p: Partial<Settings>) => void; index?: number }> = ({ s, set, index = 0 }) => {
  const t: any = (s as any).newTpl || {};
  const put = (patch: any) => set({ newTpl: { ...t, ...patch } } as any);
  const [st, setSt] = useState<any | null>(null);
  useEffect(() => { A.HWPoolStats?.().then(setSt).catch(() => {}); }, []);
  return <div className="panel pad setting-card spot rise" id="newtpl-card" style={{ ['--i' as any]: index }}>
    <div className="head"><span className="ic"><Icon.cpu /></span><div><h4>新建环境模板 · 硬件池</h4><span>一次配好随机硬件策略和防关联配方，单个新建、批量创建、表格导入都按它来</span></div></div>
    {st && <div className="hw-stats">
      <div><b className="num">{(st.windows + st.macos).toLocaleString()}</b><span>套自洽硬件组合</span></div>
      <div><b className="num">{st.windows.toLocaleString()}</b><span>Windows · 14 款显卡</span></div>
      <div><b className="num">{st.macos.toLocaleString()}</b><span>macOS · M1–M5</span></div>
      <div className={st.collisions ? 'warn' : 'ok'}><b className="num">{st.collisions}</b><span>{st.collisions ? '对环境硬件重复' : '对重复（无撞车）'}</span></div>
    </div>}
    <Toggle on={!(s as any).hwPoolOff} onChange={v => set({ hwPoolOff: !v } as any)} label="新环境从硬件池无放回抽取" hint="显卡 · 系统版本 · 核数 · 内存 · 屏幕按真实市占加权，优先抽还没被用过的组合，直到池子用完才会重复" />
    <div className="grid2">
      <Field label="批量创建选「按模板」时的系统"><select value={t.osMode || ''} onChange={e => put({ osMode: e.target.value })}><option value="">Windows</option><option value="macos">macOS</option><option value="mixed">混合（Windows 76% · macOS 24%）</option></select></Field>
      <Field label="设备类型"><select value={t.deviceType || ''} onChange={e => put({ deviceType: e.target.value })}><option value="">台式机（Mac 默认笔记本）</option><option value="laptop">笔记本</option><option value="any">台式机与笔记本混合</option></select></Field>
    </div>
    <div className="grid2">
      <Field label="默认内核"><select value={t.kernel || ''} onChange={e => put({ kernel: e.target.value })}><option value="">按设置</option><option value="chromium">开源内核</option><option value="nexcore">NexCore</option><option value="firefox">Firefox</option></select></Field>
      <Field label="WebRTC"><select value={t.webrtc || ''} onChange={e => put({ webrtc: e.target.value })}><option value="">跟随代理（默认）</option><option value="disabled">禁用</option><option value="real">真实</option></select></Field>
    </div>
    <div className="grid2">
      <Field label="默认启动网址（每行一个）"><textarea rows={2} value={(t.startUrls || []).join('\n')} onChange={e => put({ startUrls: e.target.value.split('\n').map((x: string) => x.trim()).filter(Boolean) })} placeholder="https://www.tiktok.com" /></Field>
      <Field label="默认标签（逗号分隔）"><input type="text" value={(t.tags || []).join(', ')} onChange={e => put({ tags: e.target.value.split(/[,，]/).map((x: string) => x.trim()).filter(Boolean) })} placeholder="美区, 种草" /></Field>
    </div>
    <Toggle on={!t.noNoise} onChange={v => put({ noNoise: !v })} label="Canvas / Audio / WebGL / ClientRects 防关联噪声" hint="每个环境独立种子；关闭后读取真实值" />
    <Toggle on={!!t.blockImages} onChange={v => put({ blockImages: v })} label="新环境默认禁止加载图片" hint="省流量，适合批量养号 / 采集" />
    <div className="sub" style={{ marginTop: 8 }}>字体：每个新环境都带目标系统完整的出厂字体（Windows 92 · macOS 300 · Linux 34），再按环境种子加上一部分可选语言包和 Office 字体，同机多开字体哈希互不相同。</div>
  </div>;
};

// ---------------- 同步器：仿真输入 ----------------

export const SyncTextCard: React.FC<{ windows: string[]; need?: string }> = ({ windows, need }) => {
  const toast = useToast();
  const [text, setText] = useState('');
  const [sel, setSel] = useState('');
  const [busy, setBusy] = useState('');
  const lines = text.split('\n').filter(l => l.trim()).length;
  const go = async (distinct: boolean) => {
    setBusy(distinct ? 'd' : 's');
    try {
      const r = await A.SyncTypeText(windows, text, sel, distinct);
      if (r.failed?.length) toast(`仿真输入：${r.done}/${r.total} 个窗口完成，失败：${r.failed.join('；')}`, 'bad'); else toast(`仿真输入：已在 ${r.done} 个窗口输入${distinct ? '（逐窗口不同文案）' : ''}`);
    } catch (e) { toast(err(e), 'bad'); } finally { setBusy(''); }
  };
  return <div className="sd-card sd-type">
    <div className="sd-batch-l"><b>仿真人工输入</b><span>逐字输入，带自然停顿；选「逐窗口分发」时第 1 行给第 1 个窗口，依次轮换，避免多号文案雷同</span></div>
    <textarea rows={3} value={text} onChange={e => setText(e.target.value)} placeholder={'Morning desk setup upgrade — clean cables & warm brass lamp #desksetup\nMinimalist studio lighting breakdown for creators #techsetup'} spellCheck={false} />
    <div className="sd-type-row">
      <input type="text" value={sel} onChange={e => setSel(e.target.value)} placeholder="CSS 选择器（留空 = 输入到当前焦点）" spellCheck={false} />
      <button type="button" className="btn" disabled={!!need || !text.trim() || !!busy} title={need} onClick={() => go(false)}>{busy === 's' ? <span className="sd-spin" /> : null}全窗口输入相同文案</button>
      <button type="button" className="btn primary" disabled={!!need || lines < 1 || !!busy} title={need} onClick={() => go(true)}>{busy === 'd' ? <span className="sd-spin light" /> : null}逐窗口分发不同文案{lines > 0 ? ` · ${lines} 行` : ''}</button>
    </div>
  </div>;
};

// ---------------- 首页仪表盘 ----------------

const ACT: Record<string, string> = { 'profile.create': '新建', 'profile.edit': '修改', 'profile.start': '启动', 'profile.stop': '关闭', 'profile.delete': '删除', 'profile.clone': '复制', 'profile.import': '表格导入', 'proxy.check': '检测代理', 'sync.push': '上传到云端', 'sync.pull': '从云端拉取', 'mcp.call': 'MCP 调用', 'api.call': '接口调用', 'vault.save': '保存账号', 'vault.fill': '自动填充账号', 'vault.delete': '删除账号', 'syncer.type': '同步器仿真输入', 'profile.purge': '彻底删除', 'remote.login': '远程登录', 'remote.control': '远程操作', 'remote.download': '远程下载' };

export const HomeView: React.FC<{
  profiles: Profile[]; proxies: Proxy[]; running: Set<string>; settings: Settings | null;
  go: (tab: string) => void; onCreate: () => void; onBulk: () => void; onImport: () => void; onOpen: (p: Profile) => void;
}> = ({ profiles, proxies, running, settings, go, onCreate, onBulk, onImport, onOpen }) => {
  const [logs, setLogs] = useState<any[]>([]);
  const [hw, setHw] = useState<any | null>(null);
  const vault = useVaultSummary();
  useEffect(() => {
    A.AuditLog?.({ limit: 8 }).then((r: any) => setLogs((r?.items || []).slice(0, 8))).catch(() => {});
    A.HWPoolStats?.().then(setHw).catch(() => {});
  }, [profiles.length]);
  const today = new Date(); today.setHours(0, 0, 0, 0);
  const openedToday = profiles.filter(p => (p.lastRun || 0) * 1000 >= today.getTime()).length;
  const okPx = proxies.filter(p => p.status === 'ok').length;
  const run = profiles.filter(p => running.has(p.id));
  const recent = [...profiles].sort((a, b) => (b.lastRun || 0) - (a.lastRun || 0)).slice(0, 6);
  const accounts = Object.values(vault).reduce((n, l) => n + l.length, 0);
  const stats: [string, number, string, React.ReactNode, string][] = [
    ['环境总数', profiles.length, '个浏览器环境', <Icon.layers s={15} />, 'profiles'],
    ['运行中', run.length, profiles.length ? `占 ${Math.round(run.length * 100 / profiles.length)}%` : '—', <Icon.play s={15} />, 'profiles'],
    ['今日打开', openedToday, '今天启动过的环境', <Icon.bolt s={15} />, 'profiles'],
    ['代理可用', okPx, `共 ${proxies.length} 个代理`, <Icon.globe s={15} />, 'proxies'],
  ];
  return <div className="home">
    {profiles.length === 0 ? <div className="home-hero panel spot rise">
      <div className="home-hero-t">
        <h3>从第一个浏览器环境开始</h3>
        <p>每个环境都有自己的硬件指纹、代理和登录状态，互不关联。可以单个新建、批量生成，或者把 AdsPower / 比特浏览器的表格直接导进来。</p>
        <div className="row" style={{ gap: 8 }}>
          <button className="btn primary" onClick={onCreate}><Icon.plus s={15} /> 新建环境</button>
          <button className="btn" onClick={onBulk}><Icon.layers s={15} /> 批量创建</button>
          <button className="btn" onClick={onImport}><Icon.upload s={15} /> 表格导入</button>
        </div>
      </div>
      <div className="home-hero-art" aria-hidden><i /><i /><i /><span className="ghost-dot" /></div>
    </div> : <div className="home-quick rise">
      <button className="hq primary" onClick={onCreate}><Icon.plus s={16} /><span><b>新建环境</b><small>从硬件池抽一台新设备</small></span></button>
      <button className="hq" onClick={onBulk}><Icon.layers s={16} /><span><b>批量创建</b><small>一次生成多个</small></span></button>
      <button className="hq" onClick={onImport}><Icon.upload s={16} /><span><b>表格导入</b><small>Excel · AdsPower · 比特</small></span></button>
      <button className="hq" onClick={() => go('proxies')}><Icon.globe s={16} /><span><b>添加代理</b><small>支持粘贴 curl 命令</small></span></button>
    </div>}
    <div className="home-stats">
      {stats.map(([l, n, sub, ic, t], i) => <button key={l} className="home-stat panel spot rise" style={{ ['--i' as any]: i }} onClick={() => go(t)}>
        <span className="hs-l">{ic}{l}</span><b className="num">{n}</b><span className="sub">{sub}</span>
      </button>)}
    </div>
    <div className="home-cols">
      <div className="panel home-panel rise">
        <div className="hp-head"><b>正在运行</b><button className="btn ghost sm" onClick={() => go('profiles')}>全部环境</button></div>
        {run.length === 0 ? <div className="hp-empty"><Icon.monitor s={26} /><b>当前没有运行中的环境</b><span className="sub">打开任意环境后会在这里实时显示</span></div>
          : run.slice(0, 8).map(p => <button key={p.id} className="hp-row" onClick={() => onOpen(p)}><span className="live" /><OsIcon os={p.fingerprint?.os} s={14} /><b className="ellip">{p.name}</b><AccountChips accounts={vault[p.id]} max={1} /><span className="sub ellip">{p.group || '未分组'}</span></button>)}
        {run.length === 0 && recent.length > 0 && <>
          <div className="hp-sub">最近使用</div>
          {recent.map(p => <button key={p.id} className="hp-row" onClick={() => onOpen(p)}><OsIcon os={p.fingerprint?.os} s={14} /><b className="ellip">{p.name}</b><AccountChips accounts={vault[p.id]} max={1} /><span className="sub">{p.lastRun ? ago(p.lastRun) : '从未启动'}</span></button>)}
        </>}
      </div>
      <div className="panel home-panel rise">
        <div className="hp-head"><b>最近操作</b><button className="btn ghost sm" onClick={() => go('audit')}>全部日志</button></div>
        {logs.length === 0 ? <div className="hp-empty"><Icon.terminal s={26} /><b>还没有操作记录</b><span className="sub">创建、打开或修改环境后会记录在这里</span></div>
          : logs.map((l: any, i: number) => <div key={i} className={`hp-log ${l.ok === false ? 'bad' : ''}`}><span className="hp-dot" /><span className="ellip"><b>{l.name || '—'}</b> {ACT[l.action] || l.action}</span><span className="sub num">{l.time ? ago(Math.floor(l.time / 1000)) : ''}</span></div>)}
      </div>
    </div>
    <div className="home-foot sub">
      <span><Icon.key s={12} /> {accounts} 个托管账号</span>
      {hw && <span><Icon.cpu s={12} /> 硬件池 {(hw.windows + hw.macos).toLocaleString()} 套 · 已用 {hw.usedWindows + hw.usedMacos} · {hw.collisions ? `${hw.collisions} 对重复` : '零撞车'}</span>}
      <span><Icon.terminal s={12} /> 本地 API :{settings?.apiPort ?? '—'}</span>
      <span><kbd>Ctrl K</kbd> 命令面板</span>
    </div>
  </div>;
};

// ---------------- Ctrl+K 命令面板 ----------------

export type PaletteAction = { id: string; label: string; hint?: string; icon: React.ReactNode; run: () => void; kw?: string };

export const CommandPalette: React.FC<{ profiles: Profile[]; running: Set<string>; actions: PaletteAction[]; onOpen: (p: Profile) => void; onStart: (p: Profile) => void }> = ({ profiles, running, actions, onOpen, onStart }) => {
  const [open, setOpen] = useState(false);
  const [q, setQ] = useState('');
  const [i, setI] = useState(0);
  const inp = useRef<HTMLInputElement>(null);
  const vault = useVaultSummary();
  useEffect(() => {
    const k = (e: KeyboardEvent) => { if ((e.ctrlKey || e.metaKey) && !e.shiftKey && e.key.toLowerCase() === 'k') { e.preventDefault(); setOpen(o => !o); setQ(''); setI(0); } };
    const o = () => { setOpen(true); setQ(''); setI(0); };
    window.addEventListener('keydown', k); window.addEventListener('gb:palette', o);
    return () => { window.removeEventListener('keydown', k); window.removeEventListener('gb:palette', o); };
  }, []);
  useEffect(() => { if (open) setTimeout(() => inp.current?.focus(), 20); }, [open]);
  const items = useMemo(() => {
    const s = q.trim().toLowerCase();
    const acts = actions.filter(a => !s || (a.label + ' ' + (a.kw || '') + ' ' + (a.hint || '')).toLowerCase().includes(s)).map(a => ({ kind: 'act' as const, a }));
    const profs = profiles.filter(p => {
      if (!s) return running.has(p.id);
      const acc = (vault[p.id] || []).map(v => v.username + ' ' + v.platform).join(' ');
      return (p.name + ' ' + (p.group || '') + ' ' + (p.tags || []).join(' ') + ' ' + (p.notes || '') + ' ' + acc + ' ' + ((p as any).externalId || '')).toLowerCase().includes(s);
    }).slice(0, 8).map(p => ({ kind: 'prof' as const, p }));
    return s ? [...profs, ...acts] : [...acts, ...profs];
  }, [q, profiles, running, actions, vault]);
  useEffect(() => setI(0), [q]);
  if (!open) return null;
  const pickItem = (it: any, alt = false) => { setOpen(false); if (it.kind === 'act') it.a.run(); else if (alt || !running.has(it.p.id)) (alt ? onOpen : onStart)(it.p); else onOpen(it.p); };
  return createPortal(<div className="overlay center cmdk-ov" onMouseDown={e => e.target === e.currentTarget && setOpen(false)}>
    <div className="cmdk" role="dialog" aria-label="命令面板">
      <div className="cmdk-in"><Icon.search s={16} /><input ref={inp} value={q} onChange={e => setQ(e.target.value)} placeholder="搜索环境、账号、标签，或输入命令…"
        onKeyDown={e => { if (e.key === 'Escape') setOpen(false); if (e.key === 'ArrowDown') { e.preventDefault(); setI(x => Math.min(items.length - 1, x + 1)); } if (e.key === 'ArrowUp') { e.preventDefault(); setI(x => Math.max(0, x - 1)); } if (e.key === 'Enter' && items[i]) pickItem(items[i], e.shiftKey); }} /><kbd>Esc</kbd></div>
      <div className="cmdk-list">
        {items.length === 0 && <div className="cmdk-empty sub">没有匹配的环境或命令</div>}
        {items.map((it, k) => it.kind === 'act'
          ? <button key={it.a.id} className={`cmdk-it ${k === i ? 'on' : ''}`} onMouseEnter={() => setI(k)} onClick={() => pickItem(it)}><span className="cmdk-ic">{it.a.icon}</span><b>{it.a.label}</b>{it.a.hint && <span className="sub">{it.a.hint}</span>}</button>
          : <button key={it.p.id} className={`cmdk-it ${k === i ? 'on' : ''}`} onMouseEnter={() => setI(k)} onClick={() => pickItem(it)}>
            <span className="cmdk-ic">{running.has(it.p.id) ? <span className="live" /> : <OsIcon os={it.p.fingerprint?.os} s={14} />}</span><b className="ellip">{it.p.name}</b><AccountChips accounts={vault[it.p.id]} max={1} />
            <span className="sub">{running.has(it.p.id) ? '运行中 · Enter 编辑' : 'Enter 启动 · Shift+Enter 编辑'}</span></button>)}
      </div>
      <div className="cmdk-foot sub"><span><kbd>↑</kbd><kbd>↓</kbd> 选择</span><span><kbd>Enter</kbd> 执行</span><span><kbd>Shift</kbd>+<kbd>Enter</kbd> 编辑环境</span></div>
    </div>
  </div>, document.body);
};

export { Latency };

// ---------------- 实时预览墙 ----------------

export const LiveWall: React.FC<{ profiles: Profile[]; onClose: () => void }> = ({ profiles, onClose }) => {
  const toast = useToast();
  const [out, close] = useExit(onClose);
  const [frames, setFrames] = useState<Record<string, any>>({});
  const [cols, setCols] = useState(() => Math.min(3, Math.max(1, Math.ceil(Math.sqrt(profiles.length)))));
  const [paused, setPaused] = useState(false);
  const ids = profiles.map(p => p.id).join(',');
  useEffect(() => {
    if (paused || !ids) return;
    let alive = true, t: any;
    const tick = async () => {
      try { const l: any[] = await A.LiveSnapshots(ids.split(',')); if (alive) setFrames(f => { const n = { ...f }; l.forEach(x => { n[x.id] = x.data || !n[x.id] ? x : { ...n[x.id], error: x.error }; }); return n; }); } catch { /* keep last frames */ }
      if (alive) t = setTimeout(tick, 1800);
    };
    tick();
    return () => { alive = false; clearTimeout(t); };
  }, [ids, paused]);
  return createPortal(<div className={`overlay center ${out ? 'out' : ''}`} onMouseDown={e => e.target === e.currentTarget && close()}>
    <div className="modal lw" role="dialog" aria-label="实时预览墙">
      <div className="dhead"><div className="glyph"><Icon.grid s={18} /></div><div><h3>实时预览墙</h3><div className="sub">{profiles.length} 个运行中的窗口 · 每 2 秒刷新一次 · 点击画面切到那个窗口</div></div>
        <div style={{ marginLeft: 'auto', display: 'flex', gap: 6, alignItems: 'center' }}>
          <Segmented className="compact" value={String(cols) as any} onChange={(v: any) => setCols(+v)} items={[['1', '1 列'], ['2', '2 列'], ['3', '3 列'], ['4', '4 列']] as any} />
          <button className="btn sm" onClick={() => setPaused(p => !p)}>{paused ? <><Icon.play s={12} /> 继续</> : <><Icon.stop s={12} /> 暂停</>}</button>
          <button className="btn ghost icon" onClick={() => close()}><Icon.x /></button></div></div>
      <div className="dbody">
        {profiles.length === 0 ? <div className="hp-empty"><Icon.monitor s={26} /><b>没有运行中的环境</b></div> :
        <div className="lw-grid" style={{ gridTemplateColumns: `repeat(${cols}, 1fr)` }}>
          {profiles.map(p => { const f = frames[p.id]; return <button key={p.id} className="lw-tile" onClick={() => A.FocusProfile(p.id).catch((e: any) => toast(err(e), 'bad'))} title="切到这个窗口">
            <div className="lw-img">{f?.data ? <img src={f.data} alt="" draggable={false} /> : <span className="sub">{f?.error || '正在获取画面…'}</span>}{f?.error && f?.data && <i className="lw-err" title={f.error}><Icon.alert s={12} /></i>}</div>
            <div className="lw-cap"><span className="live" /><b className="ellip">{p.name}</b><span className="sub ellip">{f?.title || f?.url || ''}</span></div>
          </button>; })}
        </div>}
      </div>
    </div>
  </div>, document.body);
};

// ---------------- 远程访问 ----------------

export const RemoteCard: React.FC<{ s: Settings; set: (p: Partial<Settings>) => void; saved: Settings; index?: number }> = ({ s, set, saved, index = 0 }) => {
  const toast = useToast();
  const x: any = s, sv: any = saved;
  const [st, setSt] = useState<any>(null);
  const [showPw, setShowPw] = useState(false);
  useEffect(() => {
    let alive = true;
    const tick = () => A.RemoteStatus?.().then((r: any) => alive && setSt(r)).catch(() => {});
    tick(); const t = setInterval(tick, 3000);
    return () => { alive = false; clearInterval(t); };
  }, [sv.remoteOn, sv.remotePort, sv.remotePass, sv.remoteScope]);
  const port = x.remotePort || 25330;
  const pw: string = x.remotePass || '';
  const weak = x.remoteOn && pw.length < 6;
  const copy = (t: string) => { navigator.clipboard?.writeText(t).then(() => toast('已复制')).catch(() => toast(t)); };
  const gen = async () => { const p = await A.RemoteGenPassword(); set({ remotePass: p } as any); setShowPw(true); };
  const cf = `cloudflared tunnel --url http://127.0.0.1:${port}`;
  const ts = `tailscale serve --bg ${port}`;
  return <div className="panel pad setting-card spot rise" id="remote-card" style={{ ['--i' as any]: index }}>
    <div className="head"><span className="ic"><Icon.monitor /></span><div><h4>远程访问 · 预览墙</h4><span>在手机或另一台电脑的浏览器里查看所有运行中的窗口，选一个直接用鼠标键盘操作，下载的文件也能取走</span></div>
      {st && <span className={`rm-state ${st.running ? 'on' : st.error ? 'bad' : ''}`}>{st.running ? <><i />运行中{st.sessions ? ` · ${st.sessions} 人在操作` : ''}</> : st.error ? '未启动' : '已关闭'}</span>}
    </div>
    <Toggle on={!!x.remoteOn} onChange={v => { set({ remoteOn: v } as any); if (v && !pw) gen(); }} label="开启远程访问" hint="开启后，之后启动的窗口在被遮挡或最小化时也保持刷新，画面不会卡住" />
    {isRemote() && (isServer()
      ? <div className="rm-lockednote"><Icon.shield s={14} /> 服务器模式：端口、密码和访问范围在服务器的 /etc/ghostbrowser.conf 里改；公网访问（隧道）可以在这里设置。</div>
      : <div className="rm-lockednote"><Icon.shield s={14} /> 你正在远程操作。远程访问和公网访问的设置只能在这台电脑上修改，这里的改动不会生效。</div>)}
    <div className="grid2">
      <Field label="端口"><input type="number" min={1024} max={65535} value={port} onChange={e => set({ remotePort: +e.target.value || 0 } as any)} /></Field>
      <Field label="访问范围">
        <select value={x.remoteScope || 'lan'} onChange={e => set({ remoteScope: e.target.value } as any)}>
          <option value="lan">局域网 + Tailscale + 本机隧道（推荐）</option>
          <option value="local">仅本机（只给 cloudflared 等隧道用）</option>
          <option value="any">任何地址（只在隧道自带访问控制时用）</option>
        </select>
      </Field>
    </div>
    <Field label="访问密码（至少 6 位，改密码会让所有人重新登录）">
      <div className="rm-pw">
        <input type={showPw ? 'text' : 'password'} value={pw} onChange={e => set({ remotePass: e.target.value } as any)} placeholder="至少 6 位" autoComplete="new-password" spellCheck={false} />
        <button type="button" className="btn ghost icon" title={showPw ? '隐藏' : '显示'} onClick={() => setShowPw(v => !v)}><Icon.eye s={15} /></button>
        <button type="button" className="btn" onClick={gen}><Icon.refresh s={14} /> 随机生成</button>
      </div>
    </Field>
    {weak && <div className="rm-note bad"><Icon.alert s={14} /> 密码少于 6 位时服务不会启动</div>}
    {x.remoteScope === 'any' && <div className="rm-note warn"><Icon.alert s={14} /> 任何能连到这个端口的人都能尝试登录。直接暴露到公网时，请在 Cloudflare Access 等隧道层再加一道验证。</div>}
    {st?.error && <div className="rm-note bad"><Icon.alert s={14} /> {st.error}</div>}
    {st?.running && st.urls?.length > 0 && <div className="rm-urls">
      <span className="sub">在同一网络的设备上打开</span>
      {st.urls.map((u: string) => <button type="button" key={u} className="rm-url" onClick={() => copy(u)} title="复制"><span className="num">{u}</span><Icon.copy s={13} /></button>)}
      {st.sessions > 0 && <button type="button" className="btn sm" onClick={() => A.RemoteKickAll().then(() => toast('已断开所有远程会话'))}>断开所有人</button>}
    </div>}
    <TunnelPanel s={s} set={set} saved={saved} />
  </div>;
};

// 公网访问：cloudflared / Tailscale — detect, one-click install, auto start
const TunnelPanel: React.FC<{ s: Settings; set: (p: Partial<Settings>) => void; saved: Settings }> = ({ s, set, saved }) => {
  const toast = useToast();
  const x: any = s, sv: any = saved;
  const [t, setT] = useState<any>(null);
  const [showLog, setShowLog] = useState(false);
  const [cfMode, setCfMode] = useState<string>((s as any).remoteCFToken ? 'token' : 'quick');
  const busyRef = useRef(false);
  useEffect(() => {
    let alive = true, h: any;
    const tick = async () => {
      try { const r = await A.TunnelStatus(); if (alive) { setT(r); busyRef.current = !!r.busy; } } catch { }
      if (alive) h = setTimeout(tick, busyRef.current ? 1000 : 3000);
    };
    tick();
    return () => { alive = false; clearTimeout(h); };
  }, [sv.remoteTunnel, sv.remoteOn, sv.remoteCFToken, sv.remotePort]);
  const prov: string = x.remoteTunnel || '';
  const savedProv: string = sv.remoteTunnel || '';
  const pending = prov !== savedProv || (x.remoteCFToken || '') !== (sv.remoteCFToken || '');
  const copy = (u: string) => { navigator.clipboard?.writeText(u).then(() => toast('已复制')).catch(() => toast(u)); };
  const call = async (fn: () => Promise<any>) => { try { await fn(); setT(await A.TunnelStatus()); busyRef.current = true; } catch (e) { toast(err(e), 'bad'); } };
  const installed = prov === 'cloudflared' ? t?.cfInstalled : prov === 'tailscale' ? t?.tsInstalled : false;
  const busy = t?.busy;
  let state = '', tone = '';
  if (!prov) state = '';
  else if (busy) { state = busy; tone = 'busy'; }
  else if (!installed) { state = '未安装'; tone = 'warn'; }
  else if (pending) { state = '保存设置后生效'; tone = 'warn'; }
  else if (!sv.remoteOn) { state = '先开启远程访问'; tone = 'warn'; }
  else if (t?.running) { state = '已连通'; tone = 'on'; }
  else if (prov === 'tailscale' && t?.tsState !== 'Running') { state = t?.tsState === 'NeedsLogin' ? '需要登录' : '未连接'; tone = 'warn'; }
  else { state = '连接中…'; tone = 'busy'; }
  return <div className="tn">
    <div className="tn-h"><b>公网访问</b><span className="sub">没有公网 IP 也能在外面打开，不用改路由器</span>{state && <span className={`tn-state ${tone}`}>{tone === 'on' && <i />}{tone === 'busy' && <span className="sd-spin" />}{state}</span>}</div>
    <div className="tn-pick" role="radiogroup">
      {([['', '不使用', '只在局域网里访问'], ['tailscale', 'Tailscale', '只有登录同一账号的设备能连，最安全'], ['cloudflared', 'Cloudflare Tunnel', '任何浏览器都能打开，可绑定自己的域名']] as [string, string, string][]).map(([id, n, d]) =>
        <button type="button" key={id} role="radio" aria-checked={prov === id} className={`tn-opt ${prov === id ? 'on' : ''}`} onClick={() => set({ remoteTunnel: id } as any)}>
          <span className="tn-r" /><span><b>{n}</b><span>{d}</span></span>
          {id && t && <span className={`tn-tag ${(id === 'cloudflared' ? t.cfInstalled : t.tsInstalled) ? 'ok' : ''}`}>{(id === 'cloudflared' ? t.cfInstalled : t.tsInstalled) ? '已安装' : '未安装'}</span>}
        </button>)}
    </div>
    {prov && t && !installed && <div className="tn-box">
      <div className="tn-box-t">{prov === 'cloudflared'
        ? <>这台电脑还没有 cloudflared。一键从 Cloudflare 官方 GitHub 下载（约 20 MB，免安装，校验 SHA-256），放到 GhostBrowser 的工具目录。</>
        : <>这台电脑还没有 Tailscale。一键下载官方安装包并安装，Windows 会弹窗请你允许一次；装好后会打开网页让你登录 Tailscale 账号。</>}</div>
      {busy ? <div className="tn-prog"><div><i style={{ width: `${Math.max(4, t.percent || 0)}%` }} /></div><span className="num">{t.percent ? `${t.percent}%` : ''}</span></div>
        : <button type="button" className="btn primary" onClick={() => call(() => A.TunnelInstall(prov))}><Icon.download s={14} /> 一键安装 {prov === 'cloudflared' ? 'cloudflared' : 'Tailscale'}</button>}
      {prov === 'cloudflared' && <Field label="GitHub 下载慢时的加速前缀（可选）"><input type="text" value={x.remoteGHMirror || ''} onChange={e => set({ remoteGHMirror: e.target.value } as any)} placeholder="例如 https://ghfast.top/" spellCheck={false} /></Field>}
    </div>}
    {prov === 'cloudflared' && t?.cfInstalled && <div className="tn-box">
      <div className="grid2">
        <Field label="隧道方式">
          <select value={x.remoteCFToken ? 'token' : cfMode} onChange={e => { setCfMode(e.target.value); if (e.target.value === 'quick') set({ remoteCFToken: '' } as any); }}>
            <option value="quick">临时地址（免账号，每次启动地址会变）</option>
            <option value="token">固定域名（Cloudflare Zero Trust 隧道令牌）</option>
          </select>
        </Field>
        <Field label="版本"><input type="text" readOnly value={`cloudflared ${t.cfVersion || ''}`} /></Field>
      </div>
      {(x.remoteCFToken || cfMode === 'token') && <div className="grid2">
        <Field label="隧道令牌（Zero Trust → Networks → Tunnels → 隧道 → 整行安装命令直接粘贴即可）"><input type="password" value={x.remoteCFToken || ''} onChange={e => { const v = e.target.value.trim(); const m = v.match(/eyJ[A-Za-z0-9_\-=.]{40,}/); set({ remoteCFToken: m ? m[0] : v } as any); }} placeholder="cloudflared.exe service install eyJhIjoi…" autoComplete="off" spellCheck={false} /></Field>
        <Field label={`公网域名（隧道里指向 http://127.0.0.1:${x.remotePort || 25330}）`}><input type="text" value={x.remoteCFHost || ''} onChange={e => set({ remoteCFHost: e.target.value } as any)} placeholder="remote.example.com" spellCheck={false} /></Field>
      </div>}
      {!pending && sv.remoteOn && <div className="tn-act"><button type="button" className="btn sm" onClick={() => call(() => A.TunnelRestart())}><Icon.refresh s={13} /> 重新连接{!x.remoteCFToken ? '（换一个地址）' : ''}</button></div>}
    </div>}
    {prov === 'tailscale' && t?.tsInstalled && <div className="tn-box">
      {t.tsState === 'Running'
        ? <div className="tn-box-t">已登录 Tailscale{t.tsName ? `，本机名 ${t.tsName}` : ''}。手机或另一台电脑装好 Tailscale、登录同一账号后，打开下面的地址即可。</div>
        : <div className="tn-box-t">Tailscale 已安装，但这台电脑还没连上。点下面按钮会打开网页登录，登录后自动连接。</div>}
      <div className="tn-act">
        {t.tsState !== 'Running' && <button type="button" className="btn primary" disabled={!!busy} onClick={() => call(() => A.TailscaleLogin())}><Icon.link s={14} /> {t.error ? '重新登录' : '登录并连接'}</button>}
        {t.tsState !== 'Running' && t.tsAuthURL && <button type="button" className="btn sm" onClick={() => { (window as any).runtime?.BrowserOpenURL ? (window as any).runtime.BrowserOpenURL(t.tsAuthURL) : window.open(t.tsAuthURL); }}>打开登录页</button>}
        {t.tsState !== 'Running' && t.tsAuthURL && <button type="button" className="btn sm" onClick={() => copy(t.tsAuthURL)}><Icon.copy s={13} /> 复制登录链接</button>}
        {t.tsState === 'Running' && sv.remoteOn && (t.tsServe
          ? <button type="button" className="btn sm" disabled={!!busy} onClick={() => call(() => A.TailscaleServe(false))}>关闭 https 地址</button>
          : <button type="button" className="btn sm" disabled={!!busy} onClick={() => call(() => A.TailscaleServe(true))}><Icon.shield s={13} /> 再开一个 https 地址（*.ts.net）</button>)}
      </div>
    </div>}
    {prov && t?.running && t.urls?.length > 0 && <div className="rm-urls">
      <span className="sub">在外网打开</span>
      {t.urls.map((u: string) => <button type="button" key={u} className="rm-url hi" onClick={() => copy(u)} title="复制"><span className="num">{u}</span><Icon.copy s={13} /></button>)}
    </div>}
    {t?.error && !busy && prov && <div className="rm-note bad"><Icon.alert s={14} /> {t.error}</div>}
    {prov === 'cloudflared' && !x.remoteCFToken && t?.running && <div className="sub tn-foot">临时地址谁拿到都能打开登录页，访问密码就是唯一的门，请设得足够长。想要固定域名和邮箱验证，换成「固定域名」并在 Cloudflare Access 里加规则。</div>}
    {t?.log?.length > 0 && prov && <div className="tn-log"><button type="button" className="tn-log-b" onClick={() => setShowLog(v => !v)}>{showLog ? '收起日志' : `查看日志（${t.log.length}）`}</button>{showLog && <pre>{t.log.join('\n')}</pre>}</div>}
  </div>;
};

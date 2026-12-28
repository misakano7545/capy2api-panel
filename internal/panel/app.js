'use strict';
/* Capy2API 控制台。结构与交互对齐 workbuddy2api-panel：
   左栏 + 视图分页 + table.acc + 弹窗(veil/dlg) + toast；视图切换时按需拉数据，
   账号池与当前视图每 5 秒静默轮询一次（setHTML 内容不变就不碰 DOM）。 */

const LS_KEY = 'capy2api.key';
const LS_THEME = 'capy2api.theme';
const LS_NAV_COLLAPSED = 'capy2api.navCollapsed';

const $ = (id) => document.getElementById(id);
const TITLES = {
  accounts: '账号池', usage: '用量', models: '模型与路由', agents: '客户端接入',
  requests: '运行指标', logs: '运行日志', proxies: '代理池', config: '配置',
};

let theme = 'auto';
try { theme = localStorage.getItem(LS_THEME) || 'auto'; } catch (e) { /* 隐私模式 */ }
let view = 'accounts';
let overviewData = null;
let modelsData = null;
let policyWritable = false;
let metricsData = null;
let logChannel = '';
let addTab = 'pwd';
let loginID = '';
let keysData = [];
let keysWritable = false;
let editKeyIndex = -1;
let booted = false;
/* 代理池（WB 面板同款）：本页与账号行下拉共用同一份快照 */
let proxyData = null, proxyPage = 1, proxyLoading = false, proxyEditID = null, proxySettingsDirty = false, proxyRegion = '';

/* ── 主题（三态：跟随系统 → 浅色 → 深色） ─────────────────────────── */
function effTheme() {
  return theme === 'auto'
    ? (matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark')
    : theme;
}
function applyTheme() {
  const eff = effTheme();
  document.documentElement.dataset.theme = eff;
  $('icoTheme').innerHTML = eff === 'light'
    ? '<circle cx="8" cy="8" r="3"/><path d="M8 1v2M8 13v2M1 8h2M13 8h2M3.2 3.2l1.4 1.4M11.4 11.4l1.4 1.4M12.8 3.2l-1.4 1.4M4.6 11.4l-1.4 1.4"/>'
    : '<path d="M13.2 9.6A5.6 5.6 0 0 1 6.4 2.8a5.6 5.6 0 1 0 6.8 6.8z"/>';
  const label = theme === 'auto'
    ? '跟随系统（当前：' + (eff === 'light' ? '浅色' : '深色') + '）'
    : (theme === 'light' ? '浅色' : '深色');
  $('btnTheme').title = '当前：' + label + '，点击切换';
  $('btnTheme').setAttribute('aria-label', '切换主题（当前：' + label + '）');
}
const mqTheme = matchMedia('(prefers-color-scheme: dark)');
if (mqTheme.addEventListener) mqTheme.addEventListener('change', () => { if (theme === 'auto') applyTheme(); });
$('btnTheme').onclick = () => {
  theme = theme === 'auto' ? (effTheme() === 'light' ? 'dark' : 'light')
    : (theme === 'light' ? 'dark' : 'auto');
  try {
    if (theme === 'auto') localStorage.removeItem(LS_THEME);
    else localStorage.setItem(LS_THEME, theme);
  } catch (e) { /* 隐私模式：退回跟随系统 */ }
  applyTheme();
};
applyTheme();

/* ── 侧栏：桌面收起 + 手机抽屉 ─────────────────────────────────────── */
function navSet(open) {
  const navEl = document.querySelector('.nav'), scrim = $('navScrim'), btn = $('btnNav');
  if (!navEl || !scrim) return;
  navEl.classList.toggle('open', open);
  scrim.classList.toggle('on', open);
  document.body.classList.toggle('nav-open', open);
  if (btn) btn.setAttribute('aria-expanded', String(open));
}
$('btnNav').onclick = () => {
  const navEl = document.querySelector('.nav');
  navSet(!navEl.classList.contains('open'));
};
$('navScrim').onclick = () => navSet(false);
function navCollapseLabel(on) {
  $('btnNavCollapse').setAttribute('aria-expanded', String(!on));
  $('btnNavCollapse').title = on ? '展开侧栏' : '收起侧栏';
  $('btnNavCollapse').setAttribute('aria-label', on ? '展开侧栏' : '收起侧栏');
}
function setNavCollapsed(on, persist = true) {
  const root = document.documentElement;
  if (root.classList.contains('nav-collapsed') === on) return;
  root.classList.add('nav-animating');
  root.classList.toggle('nav-collapsed', on);
  navCollapseLabel(on);
  if (persist) {
    try {
      if (on) localStorage.setItem(LS_NAV_COLLAPSED, '1');
      else localStorage.removeItem(LS_NAV_COLLAPSED);
    } catch (e) { /* 偏好丢失可接受 */ }
  }
  clearTimeout(setNavCollapsed._t);
  setNavCollapsed._t = setTimeout(() => root.classList.remove('nav-animating'), 240);
}
$('btnNavCollapse').onclick = () => setNavCollapsed(!document.documentElement.classList.contains('nav-collapsed'));
navCollapseLabel(document.documentElement.classList.contains('nav-collapsed'));

/* ── 基础工具 ─────────────────────────────────────────────────────── */
function toast(msg, cls) {
  const el = document.createElement('div');
  el.className = 'tst ' + (cls || '');
  el.textContent = msg;
  $('toasts').appendChild(el);
  setTimeout(() => el.remove(), 3600);
}
function esc(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}
/* setHTML：内容与上次相同就不碰 DOM（5 秒轮询重建整表时不白烧 CPU / 丢滚动位置）。 */
const lastHTML = new WeakMap();
function setHTML(el, html) {
  if (!el) return;
  if (lastHTML.get(el) === html) return;
  lastHTML.set(el, html);
  el.innerHTML = html;
}
function hhmmss(iso) {
  if (!iso) return '—';
  const d = new Date(iso);
  if (isNaN(d)) return '—';
  const p = (n) => String(n).padStart(2, '0');
  return p(d.getHours()) + ':' + p(d.getMinutes()) + ':' + p(d.getSeconds());
}
function fmtLocalDateTime(v) {
  const d = new Date(v);
  if (isNaN(d)) return '—';
  const p = (n) => String(n).padStart(2, '0');
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' +
    p(d.getHours()) + ':' + p(d.getMinutes());
}
function pct(v) {
  const n = Number(v);
  if (!isFinite(n)) return '—';
  return (n * 100).toFixed(1) + '%';
}
function ms(v) {
  if (v == null || v === 0) return '—';
  return v >= 1000 ? (v / 1000).toFixed(2) + 's' : Math.round(v) + 'ms';
}
function shortId(id) {
  if (!id) return '';
  return id.length <= 18 ? id : id.slice(0, 10) + '…' + id.slice(-6);
}
function clip(s, n) {
  s = String(s || '');
  return s.length > n ? s.slice(0, n) + '…' : s;
}
function money(v) {
  if (v == null) return '—';
  const n = Number(v);
  if (!isFinite(n)) return '—';
  return '$' + n.toFixed(4);
}
function tokenCount(v) {
  if (v == null) return '—';
  const n = Number(v);
  if (!isFinite(n)) return '—';
  return n >= 1e6 ? (n / 1e6).toFixed(2) + 'M' : String(Math.round(n));
}
async function copyText(s) {
  try {
    await navigator.clipboard.writeText(s);
    toast('已复制', 'ok');
  } catch (e) {
    toast('复制失败：' + e.message, 'err');
  }
}
function statCell(k, v, cls) {
  return '<div class="st"><span class="k">' + esc(k) + '</span><span class="v' +
    (cls ? ' ' + cls : '') + '">' + esc(v) + '</span></div>';
}

/* ── 访问密钥 ─────────────────────────────────────────────────────── */
function openKey() {
  $('keyVeil').classList.add('on');
  $('keyErr').hidden = true;
  setTimeout(() => $('keyInput').focus(), 60);
}
function storedKey() {
  try { return localStorage.getItem(LS_KEY) || ''; } catch (e) { return ''; }
}
async function api(path, opts = {}) {
  const o = Object.assign({ headers: {} }, opts);
  o.headers.Authorization = 'Bearer ' + storedKey();
  if (o.body && typeof o.body !== 'string') {
    o.headers['Content-Type'] = 'application/json';
    o.body = JSON.stringify(o.body);
  }
  const r = await fetch(path, o);
  const text = await r.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch (e) { data = { raw: text }; }
  if (r.status === 401) {
    openKey();
    const e = new Error('访问密钥无效或未填写');
    e.status = 401;
    throw e;
  }
  if (!r.ok) {
    const msg = (data && data.error && data.error.message) || ('HTTP ' + r.status);
    const e = new Error(msg);
    e.status = r.status;
    e.code = data && data.error && data.error.code;
    throw e;
  }
  return data;
}
$('btnKey').onclick = async () => {
  const v = $('keyInput').value.trim();
  if (!v) { $('keyErr').hidden = false; return; }
  try { localStorage.setItem(LS_KEY, v); } catch (e) { /* 存不进：本次会话用不了 */ }
  try {
    await api('/panel/api/overview');
    $('keyVeil').classList.remove('on');
    $('keyInput').value = '';
    $('keyErr').hidden = true;
    refreshActive(true);
    toast('已进入控制台', 'ok');
  } catch (e) {
    $('keyErr').hidden = false;
  }
};
$('keyInput').addEventListener('keydown', (e) => { if (e.key === 'Enter') $('btnKey').click(); });
$('keyVeil').addEventListener('click', (e) => {
  // 未存任何密钥时不允许点遮罩关闭，否则回到空白页无从下手。
  if (e.target === $('keyVeil') && storedKey()) $('keyVeil').classList.remove('on');
});

/* ── 导航 ─────────────────────────────────────────────────────────── */
function go(v) {
  if (!(v in TITLES)) v = 'accounts';
  navSet(false);
  view = v;
  document.querySelectorAll('.view').forEach(s => { s.hidden = s.id !== 'view-' + v; });
  document.querySelectorAll('.nav a').forEach(a => a.classList.toggle('on', a.dataset.view === v));
  $('ttl').textContent = TITLES[v];
  if (v === 'usage' && usageLoaded) renderUsage();
  if (v === 'models' && !modelsData) loadModels(true).catch(() => {});
  if (v === 'agents') renderAgents();
  if (v === 'requests') loadMetrics(true);
  if (v === 'logs') loadLogs().catch((e) => { if (e.status !== 401) toast(e.message, 'err'); });
  if (v === 'proxies') loadProxies().catch((e) => { if (e.status !== 401) toast(e.message, 'err'); });
  if (v === 'config') loadConfig().catch((e) => { if (e.status !== 401) toast(e.message, 'err'); });
}
document.querySelectorAll('.nav a').forEach(a => {
  a.onclick = (e) => {
    e.preventDefault();
    go(a.dataset.view);
    history.replaceState(null, '', '#' + a.dataset.view);
  };
});

/* ── 账号池 ───────────────────────────────────────────────────────── */
async function loadOverview(quiet) {
  try {
    overviewData = await api('/panel/api/overview');
    renderOverview();
    setConnected(true);
  } catch (e) {
    if (e.status === 401) return;
    setConnected(false);
    if (!quiet) toast(e.message, 'err');
  }
}
function setConnected(ok) {
  $('navPulse').className = 'pulse' + (ok ? '' : ' bad');
  $('navState').textContent = ok ? '已连接' : '连接失败';
}
function renderOverview() {
  const o = overviewData;
  if (!o) return;
  const accts = o.accounts || [];
  const sv = o.server || {};
  const pool = sv.pool || o.pool || {};
  const q = pool.queue || {};
  const sm = sv.models || {};
  const healthy = accts.filter(a => a.enabled && a.healthy).length;
  const disabled = accts.filter(a => !a.enabled).length;
  const inFlight = accts.reduce((s, a) => s + (a.in_flight || 0), 0);
  const devOnline = accts.filter(a => a.device_id && a.device_online).length;
  const freeN = (o.models && o.models.free ? o.models.free.length : 0);
  const queueVal = (q.queue_depth || 0) + (q.queue_max ? '/' + q.queue_max : '');

  setHTML($('accStats'),
    statCell('账号总数', accts.length) +
    statCell('可用', healthy, healthy > 0 ? 'ok' : 'bad') +
    statCell('禁用', disabled, disabled ? 'warn' : '') +
    statCell('请求中', inFlight, inFlight ? 'ok' : '') +
    statCell('设备在线', devOnline + (accts.length ? '/' + accts.length : ''), devOnline ? 'ok' : 'warn') +
    statCell('免费模型', freeN, freeN ? 'ok' : '') +
    statCell('排队等待', queueVal, q.queue_depth ? 'warn' : ''));

  $('subMeta').textContent = (o.pool && o.pool.strategy ? o.pool.strategy : '') +
    (o.pool && o.pool.loaded != null ? ' · 池内 ' + o.pool.loaded : '');
  $('navVer').textContent = o.service || 'capy2api';
  if (o.version) $('navSub').textContent = 'v' + o.version;
  $('navPool').textContent = accts.length + ' 账号 · ' + healthy + ' 可用';
  $('accNote').textContent = sm.free_at ? '模型缓存 ' + hhmmss(sm.free_at) + ' 刷新' : '模型尚未刷新';
  $('accListNote').textContent = accts.length ? accts.length + ' 个账号' : '';
  if (o.proxy_pool) {
    proxyData = o.proxy_pool;
    fillAddProxyOptions();
    if (view === 'proxies') renderProxies();
  }
  renderAccountRows(accts);
}
function renderAccountRows(accts) {
  const body = $('accBody');
  // 账号行上的代理下拉正被操作时不重建表格：5 秒轮询会把下拉换掉、焦点丢失。
  if (document.activeElement && document.activeElement.matches && document.activeElement.matches('[data-proxy-uid]')) return;
  if (!accts.length) {
    setHTML(body, '<tr><td colspan="8"><div class="empty"><div class="big">还没有账号</div>' +
      '点右上角「添加账号」：密码登录、粘贴凭证或从本机 Capy profile 导入</div></td></tr>');
    return;
  }
  const html = accts.map((a) => {
    const rowCls = !a.enabled ? 'off' : (a.healthy ? '' : 'cool');
    const name = a.name || a.email || shortId(a.uid);
    const sub = [shortId(a.uid), a.email && a.email !== name ? a.email : ''].filter(Boolean).join(' · ');
    let tags = a.enabled ? '<span class="tag ok">启用</span>' : '<span class="tag mute">停用</span>';
    if (a.auth_invalid) tags += ' <span class="tag bad">认证失效</span>';
    if (a.enabled && !a.healthy) tags += ' <span class="tag warn">不可用</span>';
    let lastErr = '';
    if (a.last_error) {
      lastErr = '<span class="acct-warn" title="' + esc(a.last_error) + '">' + esc(clip(a.last_error, 48)) + '</span>';
    }
    let dev = '<span class="dev-id">未绑定</span>';
    if (a.device_id) {
      dev = '<span class="dev-id" title="' + esc(a.device_id) + '">' + esc(shortId(a.device_id)) + '</span> ' +
        (a.device_online ? '<span class="tag ok">在线</span>' : '<span class="tag warn">离线</span>');
    }
    const warns = (a.warnings || []).map(w => '<span class="acct-warn">' + esc(w) + '</span>').join('');
    const reqs = a.requests ? String(a.requests) : '—';
    const lat = a.samples ? (ms(a.p50_ms) + ' / ' + ms(a.p95_ms)) : '—';
    const sr = a.samples ? pct(a.success_rate) : '—';
    const acts =
      '<button class="xs" data-act="test" data-uid="' + esc(a.uid) + '">测试</button>' +
      '<button class="xs" data-act="enroll" data-uid="' + esc(a.uid) + '">绑定设备</button>' +
      '<button class="xs" data-act="' + (a.enabled ? 'disable' : 'enable') + '" data-uid="' + esc(a.uid) + '">' +
        (a.enabled ? '停用' : '启用') + '</button>' +
      '<button class="xs danger" data-act="remove" data-uid="' + esc(a.uid) + '">删除</button>';

    return '<tr class="' + rowCls + '">' +
      '<td class="mark"><i></i></td>' +
      '<td class="who"><div class="nm"><span class="nm-name" title="' + esc(a.uid) + '">' + esc(name) + '</span></div>' +
        '<div class="id">' + esc(sub) + '</div>' + accountProxyHTML(a.uid) + '</td>' +
      '<td>' + dev + warns + '</td>' +
      '<td>' + tags + lastErr + '</td>' +
      '<td class="num">' + esc(reqs) + '</td>' +
      '<td class="num">' + esc(lat) + '</td>' +
      '<td class="num">' + esc(sr) + '</td>' +
      '<td class="acts"><div class="acts-inner" style="grid-template-columns:repeat(4,54px)">' + acts + '</div></td>' +
      '</tr>';
  }).join('');
  setHTML(body, html);
}
$('accBody').addEventListener('click', async (e) => {
  const btn = e.target.closest('button[data-act]');
  if (!btn) return;
  const uid = btn.dataset.uid, act = btn.dataset.act;
  const label = btn.textContent;
  btn.disabled = true;
  try {
    if (act === 'test') {
      btn.textContent = '测试中';
      const r = await api('/panel/api/accounts/' + encodeURIComponent(uid) + '/test', { method: 'POST' });
      if (r.ok) {
        toast('测试通过 (' + ms(r.ms) + ')' + (r.email ? ' · ' + r.email : '') +
          (r.device_online === false ? ' · 设备离线' : ''), 'ok');
      } else {
        toast('测试失败 [' + (r.stage || '?') + '] ' + (r.error || ''), 'err');
      }
      await loadOverview(true);
    } else if (act === 'enroll') {
      btn.textContent = '绑定中';
      const r = await api('/panel/api/accounts/' + encodeURIComponent(uid) + '/device/enroll', { method: 'POST' });
      toast('设备已注册：' + shortId(r.device_id || '') + (r.tunnel_started ? ' · 隧道已启动' : ''), 'ok');
      await loadOverview(true);
    } else if (act === 'disable' || act === 'enable') {
      await api('/panel/api/accounts/' + encodeURIComponent(uid) + '/' + act, { method: 'POST' });
      toast(act === 'disable' ? '已停用' : '已启用', 'ok');
      await loadOverview(true);
    } else if (act === 'remove') {
      if (!confirm('删除这个账号？auths 目录里的凭证文件会一起移除。')) return;
      await api('/panel/api/accounts/' + encodeURIComponent(uid) + '/remove', { method: 'POST' });
      toast('已删除', 'ok');
      await loadOverview(true);
    }
  } catch (err) {
    if (err.status !== 401) toast(err.message, 'err');
    btn.textContent = label;
  } finally {
    btn.disabled = false;
  }
});

/* ── 添加账号弹窗 ─────────────────────────────────────────────────── */
function addState(state, msg, reset) {
  $('addState').hidden = state !== 'busy';
  $('addDone').hidden = state !== 'ok';
  $('addErr').hidden = state !== 'err';
  if (state === 'ok') $('addDone').textContent = msg;
  if (state === 'err') $('addErr').textContent = msg;
  if (reset) { $('addDone').textContent = ''; $('addErr').textContent = ''; }
}
function addTabSet(tab) {
  addTab = tab;
  document.querySelectorAll('#addTabs .tab').forEach(t => t.classList.toggle('on', t.dataset.tab === tab));
  const panes = { pwd: 'addTabPwd', code: 'addTabCode', paste: 'addTabPaste', import: 'addTabImport' };
  Object.keys(panes).forEach(k => { $(panes[k]).hidden = (k !== tab); });
  document.querySelectorAll('#addVeil footer button[data-for]').forEach(b => {
    b.hidden = b.dataset.for !== tab;
  });
  $('btnVerifyCode').hidden = !(tab === 'code' && loginID);
  $('addProxyRow').hidden = !(tab === 'pwd' || tab === 'code');
  fillAddProxyOptions();
  addState('', '', true);
}
document.querySelectorAll('#addTabs .tab').forEach(t => { t.onclick = () => addTabSet(t.dataset.tab); });
$('btnAdd').onclick = () => {
  $('addVeil').classList.add('on');
  addTabSet('pwd');
  setTimeout(() => $('loginEmail').focus(), 60);
};
$('btnCloseAdd').onclick = () => $('addVeil').classList.remove('on');
$('addVeil').addEventListener('click', (e) => { if (e.target === $('addVeil')) $('addVeil').classList.remove('on'); });
function addDone(msg) {
  addState('ok', msg);
  toast(msg, 'ok');
  $('addVeil').classList.remove('on');
  loadOverview(true);
}
$('btnPwdLogin').onclick = async () => {
  const email = $('loginEmail').value.trim(), password = $('loginPassword').value;
  if (!email || !password) { addState('err', '请填写邮箱和密码'); return; }
  addState('busy');
  try {
    const r = await api('/panel/api/login/password', { method: 'POST', body: { email, password, proxy: $('addProxy').value } });
    $('loginPassword').value = '';
    addDone('已添加 ' + (r.email || r.uid) + (r.device_id ? ' · 设备 ' + shortId(r.device_id) : '') + (r.proxy ? ' · 出口 ' + r.proxy : ''));
  } catch (e) {
    addState('err', e.message);
  }
};
$('btnSendCode').onclick = async () => {
  const email = $('codeEmail').value.trim();
  if (!email) { addState('err', '请填写邮箱'); return; }
  addState('busy');
  try {
    const r = await api('/panel/api/login/start', { method: 'POST', body: { email, proxy: $('addProxy').value } });
    loginID = r.login_id;
    $('btnVerifyCode').hidden = false;
    addState('ok', r.hint || '验证码已发送');
  } catch (e) {
    addState('err', e.message);
  }
};
$('btnVerifyCode').onclick = async () => {
  const code = $('loginCode').value.trim();
  if (!loginID) { addState('err', '先发送验证码'); return; }
  if (!code) { addState('err', '请填写验证码'); return; }
  addState('busy');
  try {
    const r = await api('/panel/api/login/verify', { method: 'POST', body: { login_id: loginID, code } });
    loginID = '';
    $('loginCode').value = '';
    addDone('已添加 ' + (r.email || r.uid) + (r.device_id ? ' · 设备 ' + shortId(r.device_id) : '') + (r.proxy ? ' · 出口 ' + r.proxy : ''));
  } catch (e) {
    addState('err', e.message);
  }
};
$('btnPasteAdd').onclick = async () => {
  let body = {
    session_id: $('pasteSid').value.trim(),
    client_jwt: $('pasteJwt').value.trim(),
    device_id: $('pasteDevice').value.trim(),
  };
  const raw = $('pasteJson').value.trim();
  if (raw) {
    let parsed;
    try { parsed = JSON.parse(raw); } catch (e) { addState('err', 'dump 输出不是合法 JSON：' + e.message); return; }
    body = Object.assign({}, parsed, body);
    Object.keys(body).forEach(k => { if (!body[k]) delete body[k]; });
  }
  if (!body.session_id || !body.client_jwt) { addState('err', '需要 session_id 与 client_jwt'); return; }
  addState('busy');
  try {
    const r = await api('/panel/api/accounts/add', { method: 'POST', body });
    $('pasteJson').value = ''; $('pasteSid').value = ''; $('pasteJwt').value = ''; $('pasteDevice').value = '';
    addDone('已添加 ' + (r.email || r.uid));
  } catch (e) {
    addState('err', e.message);
  }
};
$('btnImport').onclick = async () => {
  addState('busy');
  try {
    const r = await api('/panel/api/accounts/import', { method: 'POST', body: { profile_dir: $('importDir').value.trim() } });
    addDone('已导入 ' + (r.email || r.uid));
  } catch (e) {
    addState('err', e.message);
  }
};

/* ── 用量 ─────────────────────────────────────────────────────────── */
let usageLoaded = false;
let usageData = null;
async function loadUsage() {
  $('btnUsage').disabled = true;
  $('usageNote').textContent = '拉取中…';
  try {
    usageData = await api('/panel/api/usage');
    usageLoaded = true;
    renderUsage();
  } catch (e) {
    $('usageNote').textContent = '';
    toast(e.message, 'err');
  } finally {
    $('btnUsage').disabled = false;
  }
}
function usageRowHtml(r) {
  const name = r.email || shortId(r.uid);
  let fee = '—', tok = '—', bal = '—', note = '';
  if (r.usage) {
    const t = r.usage.totals || {}, k = r.usage.tokens || {};
    fee = money(t.totalDollars != null ? t.totalDollars : t.billedDollars);
    tok = tokenCount(k.inputTokens) + ' 入 / ' + tokenCount(k.outputTokens) + ' 出';
  }
  if (r.balance) {
    if (r.balance.unlimited) bal = '无限';
    else bal = money(r.balance.remainingDollars) + (r.balance.currency ? ' ' + r.balance.currency : '');
  }
  if (!r.has_api_key) note = '无 API Key（仅轮询模式）';
  if (r.error) note = r.error;
  const cls = r.error ? 'cool' : (!r.has_api_key ? 'off' : '');
  return '<tr class="' + cls + '"><td class="mark"><i></i></td>' +
    '<td class="who"><div class="nm"><span class="nm-name">' + esc(name) + '</span></div>' +
      '<div class="id">' + esc(shortId(r.uid)) + '</div></td>' +
    '<td class="num">' + esc(fee) + '</td>' +
    '<td class="num">' + esc(tok) + '</td>' +
    '<td class="num">' + esc(bal) + '</td>' +
    '<td class="muted">' + esc(clip(note, 80)) + '</td></tr>';
}
function renderUsage() {
  const rows = (usageData && usageData.accounts) || [];
  $('usageNote').textContent = rows.length ? '更新于 ' + hhmmss(new Date().toISOString()) : '';
  if (!rows.length) {
    setHTML($('usageBody'), '<tr><td colspan="6"><div class="empty"><div class="big">没有账号</div>先到「账号池」添加账号</div></td></tr>');
    return;
  }
  setHTML($('usageBody'), rows.map(usageRowHtml).join(''));
}
$('btnUsage').onclick = loadUsage;

/* ── 模型与路由 ───────────────────────────────────────────────────── */
async function loadModels(force) {
  try {
    if (force || !modelsData) modelsData = await api('/panel/api/models');
    renderModels();
  } catch (e) {
    $('modelNote').textContent = '拉取失败：' + e.message;
    throw e;
  }
  await loadPolicy();
}
function renderModels() {
  const free = (modelsData && modelsData.free) || [];
  $('modelNote').textContent = free.length + ' 个免费模型';
  if (!free.length) {
    setHTML($('modelBody'), '<tr><td colspan="5"><div class="empty"><div class="big">没有发现免费模型</div>先确认账号可用（「账号池 → 测试」）</div></td></tr>');
    return;
  }
  setHTML($('modelBody'), free.map(m =>
    '<tr><td class="mark"><i></i></td>' +
    '<td class="mono-id">' + esc(m.id) + '</td>' +
    '<td>' + esc(m.name || '—') + '</td>' +
    '<td>' + (m.ads ? '<span class="tag ok">广告免费</span>' : '<span class="tag mute">免费</span>') + '</td>' +
    '<td>' + esc(m.provider || '—') + '</td></tr>').join(''));
}
function renderCfgInfo(c) {
  if (!c) return;
  const pool = c.pool || {};
  $('cfgInfo').innerHTML =
    '<div class="stats grid3" style="border:0;box-shadow:none;margin:0;grid-template-columns:repeat(3,1fr)">' +
      statCell('轮转策略', pool.strategy || '—') +
      statCell('单号并发', pool.max_in_flight != null ? pool.max_in_flight : '—') +
      statCell('配置可写', c.writable ? '是' : '否') +
    '</div>';
}
async function loadPolicy() {
  const c = await api('/panel/api/config');
  const m = c.models || {};
  policyWritable = !!c.writable;
  $('cfgAdsOnly').checked = !!m.ads_only;
  $('cfgAllowUnknown').checked = !!m.allow_unknown;
  $('cfgAllow').value = (m.allow || []).join('\n');
  $('cfgHidden').value = (m.hidden || []).join('\n');
  $('policyNote').textContent = policyWritable ? '' : '当前 config 只读（启动时未带 -config？）';
  $('btnSavePolicy').disabled = !policyWritable;
  renderCfgInfo(c);
}
$('btnSavePolicy').onclick = async () => {
  const lines = (s) => s.split('\n').map(x => x.trim()).filter(Boolean);
  const body = {
    models: {
      ads_only: $('cfgAdsOnly').checked,
      allow_unknown: $('cfgAllowUnknown').checked,
      allow: lines($('cfgAllow').value),
      hidden: lines($('cfgHidden').value),
    },
  };
  $('btnSavePolicy').disabled = true;
  try {
    await api('/panel/api/config', { method: 'POST', body });
    toast('模型策略已保存', 'ok');
    $('policyNote').textContent = '已保存';
  } catch (e) {
    toast(e.message, 'err');
  } finally {
    $('btnSavePolicy').disabled = !policyWritable;
  }
};
$('btnModels').onclick = () => { modelsData = null; loadModels(true).catch((e) => toast(e.message, 'err')); };

/* ── 客户端接入 ───────────────────────────────────────────────────── */
function renderAgents() {
  const base = location.origin;
  $('agBase').textContent = base + '/v1';
  $('agKey').textContent = '在「配置」页签发的具名密钥；旧版单密钥即 config.json 的 api_key';
  const key = '<your-api-key>';
  const model = (modelsData && modelsData.free && modelsData.free[0] && modelsData.free[0].id) ||
    'deepseek/deepseek-v4.1-flash-ads';
  $('agChat').textContent =
    'curl ' + base + '/v1/chat/completions \\\n' +
    '  -H "Authorization: Bearer ' + key + '" \\\n' +
    '  -H "Content-Type: application/json" \\\n' +
    '  -d \'{\n' +
    '    "model": "' + model + '",\n' +
    '    "stream": true,\n' +
    '    "messages": [{"role": "user", "content": "你好"}]\n' +
    '  }\'';
  $('agAnthropic').textContent =
    'ANTHROPIC_BASE_URL=' + base + ' \\\n' +
    'ANTHROPIC_AUTH_TOKEN=' + key + ' \\\n' +
    'ANTHROPIC_MODEL=' + model + ' \\\n' +
    'claude';
  $('agResponses').textContent =
    'curl ' + base + '/v1/responses \\\n' +
    '  -H "Authorization: Bearer ' + key + '" \\\n' +
    '  -H "Content-Type: application/json" \\\n' +
    '  -d \'{\n' +
    '    "model": "' + model + '",\n' +
    '    "input": "你好"\n' +
    '  }\'';
}
document.querySelectorAll('button[data-copy]').forEach(b => {
  b.onclick = () => copyText($(b.dataset.copy).textContent);
});

/* ── 运行指标（请求统计 + 归档） ──────────────────────────────────── */
async function loadMetrics(showErr) {
  try {
    metricsData = await api('/panel/api/request_metrics');
    renderMetrics();
  } catch (e) {
    if (showErr && e.status !== 401) toast(e.message, 'err');
  }
}
function reqRowHtml(e) {
  const cls = e.outcome === 'success' ? ''
    : (e.outcome === 'http_error' ? 'cool'
      : (e.outcome === 'stream_error' || e.outcome === 'interrupted' ? 'off' : ''));
  const out = e.outcome || (e.ok ? 'success' : (e.status ? 'http_error' : '—'));
  const good = e.ok || e.outcome === 'success';
  const outTag = good
    ? '<span class="tag ok">' + esc(out) + '</span>'
    : '<span class="tag bad">' + esc(out) + (e.status ? ' ' + e.status : '') + '</span>';
  const t = e.time || e.ts;
  const firstM = e.ttft_ms || e.ttfb_ms || 0;
  let cache = '—';
  if (e.cache_input_tokens) {
    cache = pct(e.cache_hit_rate || 0) + ' · 读 ' + tokenCount(e.cache_read_tokens) +
      ' / 入 ' + tokenCount(e.cache_input_tokens);
  }
  const src = [e.client_ip || '', (e.key_name || e.account || ''), e.session_source || ''].filter(Boolean).join(' · ');
  return '<tr class="' + cls + '"><td class="mark"><i></i></td>' +
    '<td class="num">' + esc(hhmmss(t)) + '</td>' +
    '<td>' + outTag + '</td>' +
    '<td class="mono-id">' + esc(e.path || '—') + '</td>' +
    '<td>' + esc(e.model || '—') + (e.had_tools ? ' <span class="tag warn">tools</span>' : '') + '</td>' +
    '<td>' + esc(e.account || '—') + '</td>' +
    '<td class="num">' + esc(ms(e.duration_ms)) + '</td>' +
    '<td class="num">' + esc(firstM ? ms(firstM) : '—') + '</td>' +
    '<td class="num" title="' + esc('输入 ' + (e.cache_input_tokens || 0) + ' · 读 ' + (e.cache_read_tokens || 0) +
      ' · 写 ' + (e.cache_write_tokens || 0)) + '">' + esc(cache) + '</td>' +
    '<td class="num">' + esc(e.bytes_out ? e.bytes_out + 'B' : '—') + '</td>' +
    '<td class="muted" title="' + esc(e.user_agent || '') + '">' + esc(clip(src, 40)) + '</td>' +
    '</tr>';
}
function renderMetrics() {
  const s = metricsData || {};
  setHTML($('reqStats'),
    statCell('已完成', s.completed || 0, 'ok') +
    statCell('进行中', s.in_flight || 0, s.in_flight ? 'warn' : '') +
    statCell('失败', s.failed || 0, s.failed ? 'bad' : '') +
    statCell('成功率', s.completed ? pct(s.success_rate) : '—',
      s.completed ? (s.success_rate >= 0.95 ? 'ok' : (s.success_rate >= 0.8 ? 'warn' : 'bad')) : '') +
    statCell('平均耗时', ms(s.avg_duration_ms), '') +
    statCell('P95 耗时', ms(s.duration_p95_ms), '') +
    statCell('首字 P95', ms(s.ttft_p95_ms || s.ttfb_p95_ms), ''));
  const recent = s.recent || [];
  $('reqNote').textContent = (s.archive && s.archive.enabled
    ? '归档 ' + (s.archive.files || 0) + ' 个文件 / ' + Math.round((s.archive.bytes || 0) / 1024) + ' KB'
    : '归档未启用（log.archive）') + ' · 最近 ' + recent.length + ' 条';
  if (!recent.length) {
    setHTML($('reqBody'), '<tr><td colspan="11"><div class="empty"><div class="big">还没有请求</div>客户端调用一次 /v1/chat/completions 后这里会出现记录</div></td></tr>');
  } else {
    setHTML($('reqBody'), recent.slice().reverse().map(reqRowHtml).join(''));
  }
}
$('btnMetrics').onclick = () => loadMetrics(true);
async function loadArchive() {
  const p = new URLSearchParams();
  const outcome = $('qOutcome').value.trim();
  const model = $('qModel').value.trim();
  const account = $('qAccount').value.trim();
  const ip = $('qClientIp').value.trim();
  if (outcome) p.set('outcome', outcome);
  if (model) p.set('model', model);
  if (account) p.set('account', account);
  if (ip) p.set('client_ip', ip);
  setHTML($('archBody'), '<tr><td colspan="11"><div class="empty">查询中…</div></td></tr>');
  $('btnQuery').disabled = true;
  try {
    const r = await api('/panel/api/request_logs?' + p.toString());
    if (!r.enabled) {
      setHTML($('archBody'), '<tr><td colspan="11"><div class="empty"><div class="big">归档未启用</div>在 config.json 里设 log.archive = true 后重启</div></td></tr>');
      return;
    }
    if (!r.entries || !r.entries.length) {
      setHTML($('archBody'), '<tr><td colspan="11"><div class="empty"><div class="big">没有匹配的记录</div></div></td></tr>');
      return;
    }
    setHTML($('archBody'), r.entries.map(reqRowHtml).join(''));
  } catch (e) {
    setHTML($('archBody'), '<tr><td colspan="11"><div class="empty">' + esc(e.message) + '</div></td></tr>');
  } finally {
    $('btnQuery').disabled = false;
  }
}
$('btnQuery').onclick = loadArchive;

/* ── 运行日志 ─────────────────────────────────────────────────────── */
async function loadLogs() {
  const q = logChannel ? '?ch=' + encodeURIComponent(logChannel) : '';
  const r = await api('/panel/api/logs' + q);
  const entries = r.entries || [];
  const box = $('logBox');
  if (!entries.length) {
    setHTML(box, '<div class="empty"><div class="big">暂无日志</div></div>');
  } else {
    const labels = { chat: '对话', tunnel: '隧道', sys: '系统' };
    setHTML(box, entries.map(e =>
      '<span class="ln ' + (/\b(error|failed)\b/i.test(e.text) ? 'e' : '') + '">' +
        '<span class="lch c-' + esc(e.ch || 'sys') + '">' + esc(labels[e.ch] || e.ch || '系统') + '</span>' +
        esc(hhmmss(e.ts)) + '  ' + esc(e.text) + '</span>').join(''));
  }
  $('logNote').textContent = (entries.length ? entries.length + ' 行' : '') +
    (r.dropped ? ' · 缓冲已满，最早 ' + r.dropped + ' 行已丢弃' : '');
  box.scrollTop = box.scrollHeight;
}
document.querySelectorAll('#logChips .chip').forEach(c => {
  c.onclick = () => {
    logChannel = c.dataset.ch || '';
    document.querySelectorAll('#logChips .chip').forEach(x => x.classList.toggle('on', x === c));
    loadLogs().catch((e) => { if (e.status !== 401) toast(e.message, 'err'); });
  };
});
$('btnLogs').onclick = () => loadLogs().catch((e) => { if (e.status !== 401) toast(e.message, 'err'); });

/* ── 配置：API Keys + 运行配置摘要 ────────────────────────────────── */
async function loadConfig() {
  const [k, c] = await Promise.all([api('/panel/api/keys'), api('/panel/api/config')]);
  keysData = k.keys || [];
  keysWritable = !!k.writable;
  renderKeys();
  renderCfgInfo(c);
}
function renderKeys() {
  $('keysNote').textContent = keysWritable ? keysData.length + ' 个' : '只读';
  if (!keysData.length) {
    setHTML($('keysBody'), '<tr><td colspan="7"><div class="empty"><div class="big">还没有具名密钥</div>点右上角「添加密钥」签发一个</div></td></tr>');
    return;
  }
  setHTML($('keysBody'), keysData.map((k, i) =>
    '<tr><td>' + esc(k.name) + '</td>' +
    '<td class="mono-id">' + esc(k.key_masked || '—') + '</td>' +
    '<td class="num">' + (k.rpm || '不限') + '</td>' +
    '<td class="num">' + (k.max_concurrent || '不限') + '</td>' +
    '<td>' + esc((k.models || []).join(', ') || '全部') + '</td>' +
    '<td>' + (k.disabled ? '<span class="tag mute">禁用</span>' : '<span class="tag ok">启用</span>') + '</td>' +
    '<td class="acts"><div class="acts-inner" style="grid-template-columns:repeat(2,54px)">' +
      '<button class="xs" data-key-act="edit" data-idx="' + i + '">编辑</button>' +
      '<button class="xs danger" data-key-act="del" data-idx="' + i + '">删除</button>' +
    '</div></td></tr>').join(''));
}
function openKeyEdit(idx) {
  editKeyIndex = idx;
  const k = idx >= 0 ? keysData[idx] : { name: '', key_masked: '', rpm: 0, max_concurrent: 0, models: [], disabled: false };
  $('keyEditTitle').textContent = idx >= 0 ? '编辑 API Key · ' + k.name : '添加 API Key';
  $('keyName').value = k.name || '';
  $('keySecret').value = '';
  $('keySecret').placeholder = idx >= 0 ? '留空保持原值（' + (k.key_masked || '已设置') + '）' : '留空自动生成 sk-capy-…';
  $('keyRpm').value = k.rpm || 0;
  $('keyConc').value = k.max_concurrent || 0;
  $('keyModels').value = (k.models || []).join(', ');
  $('keyDisabled').checked = !!k.disabled;
  $('keyEditVeil').classList.add('on');
  setTimeout(() => $('keyName').focus(), 60);
}
$('btnAddKey').onclick = () => openKeyEdit(-1);
$('btnKeyCancel').onclick = () => $('keyEditVeil').classList.remove('on');
$('keyEditVeil').addEventListener('click', (e) => { if (e.target === $('keyEditVeil')) $('keyEditVeil').classList.remove('on'); });
function keySpecsBlank() {
  return keysData.map((k) => ({
    name: k.name, key: '', rpm: k.rpm || 0, max_concurrent: k.max_concurrent || 0,
    models: k.models || [], disabled: !!k.disabled,
  }));
}
async function saveKeys(next) {
  await api('/panel/api/keys', { method: 'POST', body: { keys: next } });
  await loadConfig();
}
function genAPIKey() {
  const b = new Uint8Array(24);
  crypto.getRandomValues(b);
  return 'sk-capy-' + Array.from(b, x => x.toString(16).padStart(2, '0')).join('');
}
$('btnKeySave').onclick = async () => {
  const name = $('keyName').value.trim();
  if (!name) { toast('请填写名称', 'err'); return; }
  const spec = {
    name,
    key: $('keySecret').value.trim(),
    rpm: parseInt($('keyRpm').value, 10) || 0,
    max_concurrent: parseInt($('keyConc').value, 10) || 0,
    models: $('keyModels').value.split(',').map(s => s.trim()).filter(Boolean),
    disabled: $('keyDisabled').checked,
  };
  const next = keySpecsBlank();
  let createdKey = '';
  if (editKeyIndex >= 0) {
    // 改名后按同名继承空密钥会找不到原条目，必须重新填密钥。
    if (!spec.key && keysData[editKeyIndex] && spec.name !== keysData[editKeyIndex].name) {
      toast('改名字需要重新填写密钥（界面只拿得到脱敏值）', 'err');
      return;
    }
    next[editKeyIndex] = spec;
  } else {
    // 新密钥留空时本地生成：后端只按同名继承空密钥，不会替新条目造一个。
    if (!spec.key) spec.key = genAPIKey();
    createdKey = spec.key;
    next.push(spec);
  }
  $('btnKeySave').disabled = true;
  try {
    await saveKeys(next);
    $('keyEditVeil').classList.remove('on');
    if (createdKey) {
      try {
        await navigator.clipboard.writeText(createdKey);
        toast('已创建 ' + name + '，新密钥已复制到剪贴板', 'ok');
      } catch (e) {
        window.prompt('新密钥只显示这一次，请立即保存：', createdKey);
      }
    } else {
      toast('已保存', 'ok');
    }
  } catch (e) {
    toast(e.message, 'err');
  } finally {
    $('btnKeySave').disabled = false;
  }
};
$('keysBody').addEventListener('click', async (e) => {
  const btn = e.target.closest('button[data-key-act]');
  if (!btn) return;
  const idx = parseInt(btn.dataset.idx, 10);
  if (btn.dataset.keyAct === 'edit') { openKeyEdit(idx); return; }
  if (btn.dataset.keyAct === 'del') {
    const k = keysData[idx];
    if (!k || !confirm('删除密钥「' + k.name + '」？使用它的客户端会立刻 401。')) return;
    const next = keySpecsBlank().filter((_, i) => i !== idx);
    try {
      await saveKeys(next);
      toast('已删除', 'ok');
    } catch (err) {
      toast(err.message, 'err');
    }
  }
});


/* ── 代理池（从 workbuddy2api-panel 移植，去掉 cn/global 双域默认出口） ── */
const PROXY_STATES = { pending: ['warn', '待检测'], healthy: ['ok', '可用'], unhealthy: ['bad', '自动禁用'], disabled: ['bad', '手动禁用'] };

// proxyExitText 出口画像的一行描述（IP · 国家 地区 城市 住宅/机房 · ISP）。空画像返回空串。
function proxyExitText(p) {
  const e = p && p.exit;
  if (!e || !e.ip) return '';
  const kind = ({ residential: '住宅', datacenter: '机房' })[e.ip_type] || '';
  const where = [e.country, e.region, e.city].filter(Boolean).join(' ');
  return ['出口 ' + e.ip, [where, kind].filter(Boolean).join(' '), e.isp || ''].filter(Boolean).join(' · ');
}
// 出口画像推导的地区分组键/显示名（后端 View 的 region_key/region_label）。
function proxyRegionKey(p) { return (p && p.region_key) || ''; }
function proxyRegionLabel(p) { return (p && p.region_label) || '未知地区'; }
function proxyPerProxyCap() {
  const n = Number(proxyData && proxyData.health && proxyData.health.max_bindings_per_proxy || 0);
  return Number.isFinite(n) && n > 0 ? n : 0;
}
// 可用于自动分配的节点：启用且未被判不健康（待检测也算，刚导入/重启时还没探测完）。
function proxyUsable(p) { return !!p && p.enabled && p.status !== 'unhealthy'; }
function proxyGroups(list) {
  const map = new Map();
  for (const p of (list || [])) {
    const key = proxyRegionKey(p);
    let g = map.get(key);
    if (!g) { g = { key, label: proxyRegionLabel(p), proxies: [] }; map.set(key, g); }
    g.proxies.push(p);
  }
  return [...map.values()].sort((a, b) => {
    if (!!a.key !== !!b.key) return a.key ? -1 : 1;  // 未知地区排最后
    return a.label.localeCompare(b.label, 'zh-Hans-CN');
  });
}
function proxyGroupFreeCount(g, cap) {
  return g.proxies.filter(p => proxyUsable(p) && (!cap || Number(p.bound_count || 0) < cap)).length;
}
// proxyChoiceOptionsHtml 按地区分组的 <optgroup> 选项。
function proxyChoiceOptionsHtml(list) {
  const groups = proxyGroups(list), cap = proxyPerProxyCap();
  const auto = groups.filter(g => g.key && proxyGroupFreeCount(g, cap) > 0).map(g =>
    '<option value="region:' + esc(g.key) + '">固定地区 · ' + esc(g.label + '（' + proxyGroupFreeCount(g, cap) + ' 个可分配）') + '</option>').join('');
  return (auto ? '<optgroup label="固定地区（地区内自动切换）">' + auto + '</optgroup>' : '') +
    groups.map(g => '<optgroup label="' + esc('代理 · ' + g.label) + '">' +
      g.proxies.map(p => '<option value="' + esc(p.id) + '">' + esc(proxyChoiceLabel(p)) + '</option>').join('') + '</optgroup>').join('');
}
// proxyChoiceLabel 下拉选项文案：名称 · 状态 · 出口信息（有画像时带上 IP，方便按出口选）。
function proxyChoiceLabel(p) {
  const st = (PROXY_STATES[p.status] || [])[1] || p.status;
  const ex = proxyExitText(p);
  const region = p.region_key ? p.region_label : '';
  return p.name + (region ? ' · ' + region : '') + ' · ' + st + (ex ? ' · ' + ex : '');
}
// fillAddProxyOptions 填充「添加账号」弹窗的出口下拉。只列启用中的节点。
function fillAddProxyOptions() {
  const sel = $('addProxy');
  if (!sel) return;
  const cur = sel.value || 'auto';
  const list = (Array.isArray(proxyData && proxyData.proxies) ? proxyData.proxies : []).filter(p => p.enabled);
  sel.innerHTML = '<option value="auto">自动选择（随机可用代理）</option><option value="direct">直连</option>' +
    proxyChoiceOptionsHtml(list);
  sel.value = [...sel.options].some(o => o.value === cur) ? cur : 'auto';
}
function accountProxyHTML(uid) {
  if (!proxyData) return '';
  const list = Array.isArray(proxyData.proxies) ? proxyData.proxies : [];
  const binding = (proxyData.bindings && proxyData.bindings[uid]) || { mode: 'random' };
  if (!list.length && (!binding.mode || binding.mode === 'random')) return '';
  const selected = binding.mode === 'fixed' ? list.find(p => p.id === binding.proxy_id) : null;
  const current = binding.proxy_id ? list.find(p => p.id === binding.proxy_id) : null;
  const regionKey = binding.mode === 'region' ? (binding.region || '') : '';
  const regionGroup = regionKey ? proxyGroups(list).find(g => g.key === regionKey) : null;
  const regionLabel = regionGroup ? regionGroup.label : (regionKey || '未知地区');
  return '<div class="account-proxy"><select aria-label="账号代理" data-proxy-uid="' + esc(uid) + '">' +
    '<option value="random"' + (binding.mode === 'random' ? ' selected' : '') + '>默认随机</option>' +
    '<option value="direct"' + (binding.mode === 'direct' ? ' selected' : '') + '>直连</option>' +
    (regionKey ? '<option selected value="region:' + esc(regionKey) + '">' + esc('固定地区 · ' + regionLabel + (current ? ' · 当前 ' + current.name : '')) + '</option>' : '') +
    (selected ? '<option selected value="' + esc(selected.id) + '">' + esc(proxyChoiceLabel(selected) + (binding.auto ? ' · 自动分配' : '')) + '</option>' : '') +
    '</select>' +
    (binding.mode === 'fixed' && (!selected || selected.status !== 'healthy' || !selected.enabled) ? '<span class="proxy-binding-error">绑定代理不可用</span>' : '') +
    (binding.mode === 'region' && (!current || current.status === 'unhealthy' || !current.enabled) ? '<span class="proxy-binding-error">' + esc(current ? '当前节点不可用，地区内自动切换中' : '地区内暂无可用代理') + '</span>' : '') +
    '</div>';
}
function populateProxySelect(select) {
  if (!proxyData) return;
  const current = select.value;
  select.innerHTML = '<option value="random">默认随机</option><option value="direct">直连</option>' +
    proxyChoiceOptionsHtml(proxyData.proxies || []);
  if (current.startsWith('region:') && ![...select.options].some(o => o.value === current)) {
    const key = current.slice(7);
    const g = proxyGroups(proxyData.proxies || []).find(x => x.key === key);
    const opt = document.createElement('option');
    opt.value = current;
    opt.textContent = '固定地区 · ' + (g ? g.label : key) + '（当前绑定）';
    select.insertBefore(opt, select.options[2] || null);
  }
  select.value = [...select.options].some(o => o.value === current) ? current : 'random';
}
$('accBody').addEventListener('focusin', ev => {
  if (ev.target.matches && ev.target.matches('[data-proxy-uid]')) populateProxySelect(ev.target);
});
$('accBody').addEventListener('change', async ev => {
  const select = ev.target;
  if (!select.matches || !select.matches('[data-proxy-uid]')) return;
  const uid = select.dataset.proxyUid, value = select.value;
  const hadFocus = document.activeElement === select;
  select.disabled = true;
  try {
    const body = value === 'random' || value === 'direct' ? { mode: value }
      : value.startsWith('region:') ? { mode: 'region', region: value.slice(7) }
      : { mode: 'fixed', proxy_id: value };
    await api('/panel/api/accounts/' + encodeURIComponent(uid) + '/proxy', { method: 'PUT', body });
    toast(value.startsWith('region:') ? '已固定到地区代理组' : '账号代理已保存', 'ok');
  } catch (e) { toast('保存失败：' + e.message, 'err'); }
  finally {
    select.disabled = false;
    const restoreFocus = hadFocus && (document.activeElement === select || document.activeElement === document.body);
    if (restoreFocus) select.blur();
    await loadOverview(true);
    if (restoreFocus) {
      const again = [...$('accBody').querySelectorAll('[data-proxy-uid]')].find(el => el.dataset.proxyUid === uid);
      if (again) again.focus();
    }
  }
});

function proxyIcon(name) {
  const paths = {
    check: '<path d="M22 12h-4l-3 9L9 3l-3 9H2"/>',
    edit: '<path d="m16 3 5 5M4 20l4-1L21 6a2.1 2.1 0 0 0-3-3L5 16z"/>',
    remove: '<path d="M3 6h18M9 6V4h6v2M5 6l1 14h12l1-14M10 10v6M14 10v6"/>',
  };
  return '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">' + paths[name] + '</svg>';
}
function renderProxies() {
  if (!proxyData) return;
  const list = proxyData.proxies || [];
  const groups = proxyGroups(list);
  const groupByKey = new Map(groups.map(g => [g.key, g]));
  const filter = $('proxyRegionFilter');
  if (filter) {
    filter.innerHTML = '<option value="">全部地区</option>' + groups.map(g =>
      '<option value="' + esc(g.key || '__unknown__') + '">' + esc(g.label + '（' + g.proxies.length + '）') + '</option>').join('');
    if (![...filter.options].some(o => o.value === proxyRegion)) proxyRegion = '';
    filter.value = proxyRegion;
  }
  const ordered = groups.flatMap(g => g.proxies);
  const visible = proxyRegion ? ordered.filter(p => proxyRegion === '__unknown__' ? !proxyRegionKey(p) : proxyRegionKey(p) === proxyRegion) : ordered;
  const pages = Math.max(1, Math.ceil(visible.length / 25));
  proxyPage = Math.max(1, Math.min(proxyPage, pages));
  const healthy = list.filter(p => p.status === 'healthy').length;
  $('proxySummary').textContent = list.length + ' 个代理 · ' + groups.length + ' 个地区 · ' + healthy + ' 个可用';
  $('proxyPage').textContent = proxyPage + ' / ' + pages;
  $('proxyPrev').disabled = proxyPage === 1;
  $('proxyNext').disabled = proxyPage === pages;
  $('proxyCheckAll').disabled = !list.length;
  const cap = proxyPerProxyCap();
  const rows = [];
  let lastKey = null;
  for (const p of visible.slice((proxyPage - 1) * 25, proxyPage * 25)) {
    const key = proxyRegionKey(p);
    if (key !== lastKey) {
      lastKey = key;
      const g = groupByKey.get(key) || { label: proxyRegionLabel(p), proxies: [p] };
      const usable = g.proxies.filter(x => proxyUsable(x) && x.status === 'healthy').length;
      const bound = g.proxies.reduce((sum, x) => sum + Number(x.bound_count || 0), 0);
      rows.push('<tr class="proxy-group-head"><td colspan="9"><b>' + esc(g.label) + '</b>' +
        '<span class="note">' + g.proxies.length + ' 个代理 · ' + usable + ' 个可用 · 已绑定 ' + bound + ' 个账号 · ' +
        (cap ? '每代理上限 ' + cap : '每代理不限') + '</span></td></tr>');
    }
    const st = PROXY_STATES[p.status] || ['warn', p.status];
    const action = (type, label, disabled = false) => '<button class="icon ghost' + (type === 'remove' ? ' danger' : '') + '" data-proxy-action="' + type + '" data-id="' + esc(p.id) + '" title="' + esc(label) + '" aria-label="' + esc(label + ' ' + p.name) + '"' + (disabled ? ' disabled' : '') + '>' + proxyIcon(type) + '</button>';
    const exitText = proxyExitText(p);
    const exitTitle = p.exit ? [p.exit.country_code, p.exit.asn].filter(Boolean).join(' · ') : '';
    const exitNote = exitText
      ? '<div class="note"' + (exitTitle ? ' title="' + esc(exitTitle) + '"' : '') + '>' + esc(exitText) + '</div>'
      : '';
    const bound = Number(p.bound_count || 0);
    const capTag = cap && bound > cap ? ' <span class="tag bad">超上限</span>'
      : (cap && bound === cap ? ' <span class="tag warn">已满</span>' : '');
    rows.push('<tr><td class="proxy-name"><b>' + esc(p.name) + '</b><div class="note">' + esc(p.protocol.toUpperCase()) + '</div></td>' +
      '<td class="proxy-address">' + esc(p.url) + (p.password_set ? '<div class="note">已设置密码</div>' : '') + exitNote + '</td>' +
      '<td><span class="tag ' + st[0] + '">' + (p.checking ? '检测中' : esc(st[1])) + '</span></td>' +
      '<td class="num">' + (p.checked_at && !p.checked_at.startsWith('0001-') ? p.latency_ms + ' ms' : '—') + '</td>' +
      '<td class="note">' + (p.checked_at && !p.checked_at.startsWith('0001-') ? esc(fmtLocalDateTime(p.checked_at)) : '—') + '</td>' +
      '<td class="proxy-error">' + esc(p.last_error || '—') + '</td><td class="num">' + bound + capTag + '</td>' +
      '<td><input type="checkbox" data-proxy-toggle="' + esc(p.id) + '" aria-label="' + esc('启用 ' + p.name) + '"' + (p.enabled ? ' checked' : '') + '></td>' +
      '<td><div class="proxy-actions">' + action('check', '检测', p.checking) + action('edit', '编辑') + action('remove', p.bound_count ? '先解除账号绑定' : '删除', p.bound_count > 0) + '</div></td></tr>');
  }
  setHTML($('proxyBody'), rows.length ? rows.join('') : '<tr><td colspan="9"><div class="empty">' + (proxyRegion ? '该地区没有代理' : '代理池为空') + '</div></td></tr>');
  if (!proxySettingsDirty) {
    const s = proxyData.health;
    $('proxyHealthURL').value = s.url;
    $('proxyInterval').value = s.interval_seconds;
    $('proxyTimeout').value = s.timeout_seconds;
    $('proxyFailures').value = s.failure_threshold;
    $('proxySuccesses').value = s.success_threshold;
    $('proxyMaxBindings').value = s.max_bindings_per_proxy || 0;
    $('proxyRebindMinutes').value = s.rebind_minutes || 0;
  }
}
async function loadProxies(quiet = false) {
  if (proxyLoading) return;
  proxyLoading = true;
  try {
    proxyData = await api('/panel/api/proxies');
    renderProxies();
    fillAddProxyOptions();
  } catch (e) {
    $('proxySummary').textContent = '读取失败：' + e.message;
    if (!quiet && e.status !== 401) toast(e.message, 'err');
  } finally { proxyLoading = false; }
}
$('proxyAdd').onclick = () => {
  $('proxyImportPanel').open = true;
  $('proxyLines').focus();
};
$('proxyAddWarp').onclick = async () => {
  const button = $('proxyAddWarp');
  button.disabled = true;
  try {
    await api('/panel/api/proxies/warp', { method: 'POST' });
    toast('已注册并添加 WARP 节点，正在探测');
    await loadProxies();
  } catch (e) { toast('添加 WARP 失败：' + e.message, 'err'); }
  finally { button.disabled = false; }
};
$('proxyRegionFilter').onchange = ev => {
  proxyRegion = ev.target.value;
  proxyPage = 1;
  renderProxies();
};
$('proxyPrev').onclick = () => { proxyPage--; renderProxies(); };
$('proxyNext').onclick = () => { proxyPage++; renderProxies(); };
$('proxyImport').onclick = async () => {
  const button = $('proxyImport'), lines = $('proxyLines').value;
  if (!lines.trim()) { $('proxyLines').focus(); return; }
  button.disabled = true;
  try {
    const data = await api('/panel/api/proxies', { method: 'POST', body: { lines } });
    const rows = data.results || [];
    const unsupported = rows.filter(r => r.status === 'unsupported').length;
    $('proxyImportResults').textContent = '添加 ' + rows.filter(r => r.status === 'added').length + ' 个 · 重复 ' + rows.filter(r => r.status === 'duplicate').length + ' 个 · 无效 ' + rows.filter(r => r.status === 'invalid').length + ' 个' +
      (unsupported ? ' · 不支持的协议 ' + unsupported + ' 个' : '') +
      rows.filter(r => r.status === 'invalid' || r.status === 'unsupported').map(r => '\n第 ' + r.line + ' 行' + (r.name ? '（' + r.name + '）' : '') + '：' + r.error).join('');
    const inputLines = lines.split('\n');
    $('proxyLines').value = rows.filter(r => r.status === 'invalid').map(r => inputLines[r.line - 1]).join('\n');
    await loadProxies();
  } catch (e) { toast('添加失败：' + e.message, 'err'); }
  finally { button.disabled = false; }
};
$('proxyCheckAll').onclick = async () => {
  const button = $('proxyCheckAll');
  button.disabled = true;
  try { await api('/panel/api/proxies/check', { method: 'POST' }); toast('检测已排队', 'ok'); await loadProxies(); }
  catch (e) { toast(e.message, 'err'); }
  finally { button.disabled = false; }
};
$('proxyBody').addEventListener('click', async ev => {
  const button = ev.target.closest('button[data-proxy-action]');
  if (!button) return;
  const { id, proxyAction: action } = button.dataset;
  const item = proxyData && proxyData.proxies.find(p => p.id === id);
  if (!item) return;
  if (action === 'edit') {
    proxyEditID = id;
    $('proxyName').value = item.name;
    $('proxyURL').value = item.url;
    $('proxyPassword').value = '';
    $('proxyEditor').hidden = false;
    $('proxyName').focus();
    return;
  }
  button.disabled = true;
  try {
    if (action === 'remove' && !confirm('删除代理「' + item.name + '」？')) return;
    await api('/panel/api/proxies/' + encodeURIComponent(id) + (action === 'check' ? '/check' : ''), { method: action === 'check' ? 'POST' : 'DELETE' });
    if (action === 'remove' && proxyEditID === id) { proxyEditID = null; $('proxyEditor').hidden = true; }
    toast(action === 'check' ? '检测已排队' : '代理已删除', 'ok');
    await loadProxies();
  } catch (e) { toast(e.message, 'err'); }
  finally { button.disabled = false; }
});
$('proxyBody').addEventListener('change', async ev => {
  const input = ev.target;
  if (!input.matches || !input.matches('[data-proxy-toggle]')) return;
  input.disabled = true;
  try {
    await api('/panel/api/proxies/' + encodeURIComponent(input.dataset.proxyToggle), { method: 'PATCH', body: { enabled: input.checked } });
    await loadProxies();
  } catch (e) { input.checked = !input.checked; toast(e.message, 'err'); }
  finally { input.disabled = false; }
});
$('proxyCancel').onclick = () => {
  const id = proxyEditID;
  proxyEditID = null;
  $('proxyEditor').hidden = true;
  $('proxyPassword').value = '';
  const origin = [...$('proxyBody').querySelectorAll('[data-proxy-action="edit"]')].find(el => el.dataset.id === id);
  (origin || $('proxyAdd')).focus();
};
$('proxySave').onclick = async () => {
  if (!proxyEditID) return;
  const button = $('proxySave');
  button.disabled = true;
  try {
    await api('/panel/api/proxies/' + encodeURIComponent(proxyEditID), { method: 'PATCH', body: {
      name: $('proxyName').value, url: $('proxyURL').value, password: $('proxyPassword').value,
    } });
    await loadProxies();
    $('proxyCancel').click();
    toast('代理已保存', 'ok');
  } catch (e) { toast(e.message, 'err'); }
  finally { button.disabled = false; }
};
$('proxyHealthFields').addEventListener('input', () => { proxySettingsDirty = true; });
$('proxyHealthSave').onclick = async () => {
  const button = $('proxyHealthSave');
  button.disabled = true;
  try {
    await api('/panel/api/proxies/health', { method: 'PUT', body: {
      url: $('proxyHealthURL').value, interval_seconds: Number($('proxyInterval').value), timeout_seconds: Number($('proxyTimeout').value),
      failure_threshold: Number($('proxyFailures').value), success_threshold: Number($('proxySuccesses').value),
      max_bindings_per_proxy: Number($('proxyMaxBindings').value), rebind_minutes: Number($('proxyRebindMinutes').value),
    } });
    proxySettingsDirty = false;
    toast('测活设置已保存', 'ok');
    await loadProxies();
  } catch (e) { toast(e.message, 'err'); }
  finally { button.disabled = false; }
};

/* ── 轮询与启动 ───────────────────────────────────────────────────── */
async function refreshActive(showErr) {
  // 侧栏状态 / 顶栏元信息来自 overview，任何视图下都要刷新它（代价很小）。
  if (view === 'accounts') await loadOverview(!showErr);
  else {
    await loadOverview(true);
    if (view === 'logs') await loadLogs().catch(() => {});
    else if (view === 'requests') await loadMetrics(showErr);
    else if (view === 'usage' && usageLoaded) await loadUsage();
  }
}
$('btnRefresh').onclick = () => {
  if (view === 'accounts') loadOverview(false);
  else if (view === 'usage') loadUsage();
  else if (view === 'models') { modelsData = null; loadModels(true).catch((e) => toast(e.message, 'err')); }
  else if (view === 'agents') renderAgents();
  else if (view === 'requests') loadMetrics(true);
  else if (view === 'logs') loadLogs().catch((e) => toast(e.message, 'err'));
  else if (view === 'proxies') loadProxies();
  else if (view === 'config') loadConfig().catch((e) => toast(e.message, 'err'));
};
async function boot() {
  if (booted) return;
  booted = true;
  const hash = (location.hash || '#accounts').slice(1);
  go(hash in TITLES ? hash : 'accounts');
  await loadOverview(true);
  setInterval(() => {
    if (document.hidden) return;
    const p = refreshActive(false);
    if (p && p.catch) p.catch(() => {});
  }, 5000);
}
setTimeout(boot, 0);

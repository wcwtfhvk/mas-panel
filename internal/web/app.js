/* MAS Panel management UI - no build step, embedded into the Go binary. */
(function () {
  'use strict';
  const $ = s => document.querySelector(s);
  const el = id => document.getElementById(id);
  const esc = s => String(s == null ? '' : s).replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  const fmt = ts => { if (!ts) return '—'; const d = new Date(Number(ts) * 1000); return isNaN(d) ? '—' : d.toLocaleString(); };
  const attr = s => esc(s);

  const S = {
    lang: localStorage.getItem('mp_lang') || 'zh',
    theme: localStorage.getItem('mp_theme') || 'light',
    page: 'overview', user: null, cache: {}, scriptID: '', logKind: 'audit'
  };

  const I = {
    zh: {
      login_sub: '自托管脚本分发控制台', user: '用户名', pass: '密码', totp: '两步验证码', login: '登录',
      overview: '概览', domains: '域名管理', cert: '证书管理', scripts: '脚本分发', users: '用户与认证', settings: '系统设置',
      refresh: '刷新', save: '保存', add: '新增', edit: '编辑', del: '删除', enable: '启用', disable: '停用', primary: '设为主域名',
      actions: '操作', note: '备注', status: '状态', domain: '域名', role: '角色', enabled: '已启用', disabled: '已停用',
      cert_expiry: '证书有效期', days_left: '剩余天数', days: '天', onekey: '一键命令', copy: '复制',
      script_cache: '本地脚本缓存', audit: '最近审计记录', system: '系统信息', confirm: '确认',
      site_settings: '站点设置', security_settings: '安全设置', backup: '备份与恢复', logout: '退出',
      cancel: '取消', close: '关闭', no_data: '暂无数据', saved: '已保存', done: '完成'
    },
    en: {
      login_sub: 'Self-hosted script distributor', user: 'Username', pass: 'Password', totp: '2FA code', login: 'Sign in',
      overview: 'Overview', domains: 'Domains', cert: 'Certificates', scripts: 'Scripts', users: 'Users & Auth', settings: 'System',
      refresh: 'Refresh', save: 'Save', add: 'Add', edit: 'Edit', del: 'Delete', enable: 'Enable', disable: 'Disable', primary: 'Set primary',
      actions: 'Actions', note: 'Note', status: 'Status', domain: 'Domain', role: 'Role', enabled: 'Enabled', disabled: 'Disabled',
      cert_expiry: 'Certificate validity', days_left: 'Days left', days: 'days', onekey: 'One-line command', copy: 'Copy',
      script_cache: 'Local script cache', audit: 'Recent audit log', system: 'System info', confirm: 'Confirm',
      site_settings: 'Site settings', security_settings: 'Security', backup: 'Backup & restore', logout: 'Logout',
      cancel: 'Cancel', close: 'Close', no_data: 'No data', saved: 'Saved', done: 'Done'
    }
  };
  const t = k => (I[S.lang] && I[S.lang][k]) || I.zh[k] || k;
  const MENU = [
    { id: 'overview', ico: '◧' }, { id: 'domains', ico: '◎' }, { id: 'cert', ico: '🔒' },
    { id: 'scripts', ico: '⌘' }, { id: 'users', ico: '☺' }, { id: 'settings', ico: '⚙' }
  ];

  function applyTheme() {
    document.body.dataset.theme = S.theme;
    localStorage.setItem('mp_theme', S.theme);
    const icon = S.theme === 'dark' ? '☀' : '🌙';
    el('login-theme').textContent = icon;
    if (el('top-theme')) el('top-theme').textContent = icon;
  }
  function applyStatic() {
    el('login-title').textContent = 'MAS Panel';
    el('login-sub').textContent = t('login_sub');
    el('lb-user').textContent = t('user');
    el('lb-pass').textContent = t('pass');
    el('lb-totp').textContent = t('totp');
    el('login-btn').textContent = t('login');
    el('login-lang').textContent = S.lang === 'zh' ? 'EN' : '中';
    if (el('top-lang')) el('top-lang').textContent = S.lang === 'zh' ? 'EN' : '中';
  }
  function applyLang() { localStorage.setItem('mp_lang', S.lang); applyStatic(); renderMenu(); if (!el('app').classList.contains('hidden')) navigate(S.page); }

  async function api(path, opt) {
    opt = opt || {};
    const res = await fetch(path, Object.assign({ credentials: 'same-origin', headers: { 'Content-Type': 'application/json' } }, opt));
    let data = {};
    try { data = await res.json(); } catch (e) { /* non-JSON response */ }
    if (res.status === 401) { showLogin(); throw new Error(data.error || 'session expired'); }
    if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
    return data;
  }
  const post = (p, obj) => api(p, { method: 'POST', body: JSON.stringify(obj || {}) });
  const put = (p, obj) => api(p, { method: 'PUT', body: JSON.stringify(obj || {}) });
  const del = p => api(p, { method: 'DELETE' });

  let toastTimer;
  function toast(msg, bad) {
    const n = el('toast');
    n.textContent = msg;
    n.style.borderLeft = '4px solid ' + (bad ? '#f87171' : '#22c55e');
    n.classList.remove('hidden');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => n.classList.add('hidden'), 3600);
  }
  function modal(title, html) {
    el('modal-title').textContent = title;
    el('modal-body').innerHTML = html;
    el('modal').classList.remove('hidden');
  }
  function closeModal() { el('modal').classList.add('hidden'); }
  let confirmCB = null;
  function confirmBox(msg, cb) {
    confirmCB = cb;
    modal(t('confirm'), '<p style="margin:14px 0;font-size:13px">' + esc(msg) + '</p><div class="row end"><button class="btn" data-act="close-modal">' + t('cancel') + '</button><button class="btn danger" data-act="confirm-yes">' + t('confirm') + '</button></div>');
  }
  function val(f, id) { const n = f.querySelector('#' + id); return n ? n.value.trim() : ''; }
  function checked(f, id) { const n = f.querySelector('#' + id); return !!(n && n.checked); }
  const badge = (ok, text) => '<span class="badge ' + (ok ? 'ok' : 'danger') + '">' + esc(text) + '</span>';
  const head = (title, sub, right) => '<div class="page-head"><div><h2>' + esc(title) + '</h2><div class="sub">' + esc(sub || '') + '</div></div><div class="row">' + (right || '') + '</div></div>';

  // ---------- boot ----------
  function showLogin() {
    el('login').classList.remove('hidden');
    el('app').classList.add('hidden');
  }
  function showApp() {
    el('login').classList.add('hidden');
    el('app').classList.remove('hidden');
    el('top-user').textContent = S.user.username + ' · ' + S.user.role;
    el('brand-text').textContent = 'MAS Panel';
    renderMenu();
    navigate(S.page);
  }
  function renderMenu() {
    const nav = el('menu');
    nav.innerHTML = MENU.filter(m => !(m.id === 'users' && S.user && S.user.role !== 'admin')).map(m =>
      '<button data-act="nav" data-id="' + m.id + '" class="' + (S.page === m.id ? 'active' : '') + '"><span class="ico">' + m.ico + '</span>' + esc(t(m.id)) + '</button>'
    ).join('') + '<div style="height:12px"></div><button data-act="logout"><span class="ico">⏻</span>' + t('logout') + '</button>';
    el('crumb').textContent = t(S.page);
  }
  async function navigate(p) {
    S.page = p;
    renderMenu();
    el('sidebar').classList.remove('open');
    el('page').innerHTML = '<div class="card muted">…</div>';
    try { await PAGES[p](); } catch (e) { el('page').innerHTML = '<div class="card err">' + esc(e.message) + '</div>'; }
  }

  el('login-form').addEventListener('submit', async e => {
    e.preventDefault();
    const btn = el('login-btn'); btn.disabled = true;
    el('login-error').classList.add('hidden');
    try {
      const d = await post('/api/auth/login', {
        username: el('login-user').value.trim(), password: el('login-pass').value, totp: el('login-totp').value.trim()
      });
      S.user = d.user; el('login-pass').value = ''; showApp();
    } catch (err) {
      const box = el('login-error');
      box.textContent = err.message; box.classList.remove('hidden');
      if (/2FA|code required/i.test(err.message)) el('totp-row').classList.remove('hidden');
    } finally { btn.disabled = false; }
  });

  // ---------- pages ----------

  const PAGES = {};

  PAGES.overview = async function () {
    const d = await api('/api/overview');
    S.cache.overview = d;
    const c = d.cert, days = c.days_left, alert = c.alert;
    const pct = Math.max(2, Math.min(100, Math.round((days < 0 ? 0 : days) / 90 * 100)));
    const cls = days < 0 || days <= 7 ? 'danger' : (alert ? 'warn' : '');
    const certCard = '<div class="card"><div class="card-head"><div><h3>' + t('cert_expiry') + '</h3><div class="desc">' + esc(c.message) + '</div></div>' + (alert ? '<span class="badge warn">⚠ ' + t('days_left') + ' ' + days + '</span>' : '<span class="badge ok">OK</span>') + '</div>' +
      '<div class="row" style="justify-content:space-between"><span class="muted">' + t('days_left') + '</span><b class="' + cls + '">' + (days < 0 ? '已过期' : days + ' ' + t('days')) + '</b></div>' +
      '<div class="progress ' + cls + '"><i style="width:' + pct + '%"></i></div>' +
      '<div class="kv" style="margin-top:14px"><span class="k">模式 / Mode</span><span>' + esc(c.mode) + '</span><span class="k">来源 / Source</span><span>' + esc(c.source) + '</span>' +
      '<span class="k">CN / SAN</span><span>' + esc(c.primary ? c.primary.common_name : '—') + '</span>' +
      '<span class="k">到期 / NotAfter</span><span>' + esc(c.primary ? c.primary.not_after : '—') + '</span>' +
      '<span class="k">签发者 / Issuer</span><span>' + esc(c.primary ? c.primary.issuer : '—') + '</span></div>' +
      '<div class="row" style="margin-top:14px"><button class="btn sm" data-act="nav" data-id="cert">' + t('cert') + ' →</button></div></div>';
    const cmd = d.command;
    const oneKey = '<div class="card"><div class="card-head"><h3>' + t('onekey') + '</h3><span class="badge info">' + esc(d.primary_domain) + '</span></div>' +
      '<div class="code" id="cmd-text">' + esc(cmd) + '</div>' +
      '<div class="row" style="margin-top:12px"><button class="btn primary sm" data-act="copy" data-copy="' + attr(cmd) + '">' + t('copy') + '</button><button class="btn sm" data-act="nav" data-id="scripts">' + t('scripts') + ' →</button></div>' +
      '<div class="hint">备用：iex (curl.exe -s --doh-url https://1.1.1.1/dns-query https://' + esc(d.primary_domain) + ' | Out-String)</div></div>';
    const scripts = '<div class="card"><div class="card-head"><h3>' + t('script_cache') + '</h3></div><div class="tbl-wrap"><table><thead><tr><th>Profile</th><th>SHA256</th><th>Size</th><th>同步时间</th><th>错误</th></tr></thead><tbody>' +
      (d.scripts.length ? d.scripts.map(p => '<tr><td>' + esc(p.name) + '</td><td><code>' + esc((p.content_hash || '—').slice(0, 20)) + '</code></td><td>' + (p.content_size || 0) + ' B</td><td>' + fmt(p.fetched_at) + '</td><td class="' + (p.last_error ? 'danger' : '') + '">' + esc((p.last_error || '—').slice(0, 60)) + '</td></tr>').join('') : '<tr><td colspan="5" class="muted">' + t('no_data') + '</td></tr>') +
      '</tbody></table></div></div>';
    const audit = '<div class="card"><div class="card-head"><h3>' + t('audit') + '</h3></div><div class="tbl-wrap"><table><thead><tr><th>时间</th><th>事件</th><th>操作者</th><th>详情</th></tr></thead><tbody>' +
      (d.audit.length ? d.audit.slice(0, 12).map(x => '<tr><td>' + fmt(x.ts) + '</td><td>' + esc(x.event) + '</td><td>' + esc(x.actor) + '</td><td class="muted">' + esc(String(x.detail || '').slice(0, 90)) + '</td></tr>').join('') : '<tr><td colspan="4" class="muted">' + t('no_data') + '</td></tr>') +
      '</tbody></table></div></div>';
    el('page').innerHTML = head(t('overview'), d.site_name + ' · v' + d.version + ' · uptime ' + Math.floor(d.uptime_seconds / 60) + ' min',
      '<button class="btn" data-act="refresh">' + t('refresh') + '</button>') +
      '<div class="grid g4"><div class="stat"><div class="k">域名 Domains</div><div class="v">' + d.counts.domains + '</div><div class="hint">主域名 ' + esc(d.primary_domain) + '</div></div>' +
      '<div class="stat"><div class="k">用户 Users</div><div class="v">' + d.counts.users + '</div><div class="hint">JWT 会话</div></div>' +
      '<div class="stat"><div class="k">脚本 Profiles</div><div class="v">' + d.counts.scripts + '</div><div class="hint">本地自托管缓存</div></div>' +
      '<div class="stat"><div class="k">今日请求 Requests</div><div class="v">' + d.counts.requests_today + '</div><div class="hint">引导脚本命中 ' + d.counts.bootstrap_hits_today + '</div></div></div>' +
      '<div class="grid g2" style="margin-top:16px">' + certCard + oneKey + '</div>' + scripts + audit;
    el('side-version').textContent = 'v' + d.version + ' · ' + d.listen.cert_mode;
  };

  PAGES.domains = async function () {
    const d = await api('/api/domains');
    const st = await api('/api/settings');
    const prof = await api('/api/scripts');
    S.cache.profiles = prof.items;
    const rows = d.items.map(x => '<tr><td><b>' + esc(x.name) + '</b>' + (x.is_primary ? ' <span class="badge info">主域名</span>' : '') + '</td><td class="muted">' + esc(x.note || '—') + '</td><td>' + esc(x.script_id) + '</td><td>' + badge(x.enabled, x.enabled ? t('enabled') : t('disabled')) + '</td><td class="row">' +
      '<button class="btn sm" data-act="domain-edit" data-id="' + attr(x.id) + '">' + t('edit') + '</button>' +
      (x.is_primary ? '' : '<button class="btn sm" data-act="domain-primary" data-id="' + attr(x.id) + '">' + t('primary') + '</button><button class="btn sm danger" data-act="domain-delete" data-id="' + attr(x.id) + '">' + t('del') + '</button>') +
      '</td></tr>').join('');
    el('page').innerHTML = head(t('domains'), '多域名绑定与主域名切换 · 当前主域名：' + d.primary,
      '<button class="btn primary" data-act="domain-new">+ ' + t('add') + '</button><button class="btn" data-act="refresh">' + t('refresh') + '</button>') +
      '<div class="card"><div class="card-head"><h3>域名列表</h3><span class="badge info">' + d.items.length + '</span></div><div class="tbl-wrap"><table><thead><tr><th>' + t('domain') + '</th><th>' + t('note') + '</th><th>脚本档</th><th>' + t('status') + '</th><th>' + t('actions') + '</th></tr></thead><tbody>' + (rows || '<tr><td colspan="5" class="muted">' + t('no_data') + '</td></tr>') + '</tbody></table></div></div>' +
      '<div class="grid g2"><div class="card"><div class="card-head"><h3>访问策略</h3></div><form data-form="strict-host"><label class="chk"><input type="checkbox" id="strict_host" ' + (st.strict_host ? 'checked' : '') + '>严格 Host 校验（仅允许列表内已启用域名分发）</label><div class="hint">管理口用 IP / localhost 访问始终放行。关闭后任意 Host 均可取脚本。</div><button class="btn primary" type="submit">' + t('save') + '</button></form></div>' +
      '<div class="card"><div class="card-head"><h3>当前命令</h3></div><div class="code">irm https://' + esc(d.primary) + ' | iex</div><div class="row" style="margin-top:12px"><button class="btn sm" data-act="copy" data-copy="' + attr('irm https://' + d.primary + ' | iex') + '">' + t('copy') + '</button></div><div class="hint">切换主域名后，引导脚本内所有下载地址自动跟随。</div></div></div>';
  };

  PAGES.cert = async function () {
    const c = await api('/api/cert/status');
    S.cache.cert = c;
    const p = c.primary;
    const cls = c.days_left < 0 || c.days_left <= 7 ? 'danger' : (c.alert ? 'warn' : '');
    const pct = Math.max(2, Math.min(100, Math.round((c.days_left < 0 ? 0 : c.days_left) / 90 * 100)));
    const info = '<div class="card"><div class="card-head"><div><h3>证书状态</h3><div class="desc">' + esc(c.message) + '</div></div>' + (c.alert ? '<span class="badge warn">需要续签</span>' : '<span class="badge ok">正常</span>') + '</div>' +
      '<div class="row" style="justify-content:space-between"><span class="muted">' + t('days_left') + '</span><b class="' + cls + '">' + (c.days_left < 0 ? '已过期' : c.days_left + ' ' + t('days')) + '</b></div><div class="progress ' + cls + '"><i style="width:' + pct + '%"></i></div>' +
      '<div class="kv" style="margin-top:12px"><span class="k">模式</span><span>' + esc(c.mode) + '</span><span class="k">来源</span><span>' + esc(c.source) + '</span><span class="k">ACME 邮箱</span><span>' + esc(c.acme_email || '—') + '</span><span class="k">告警阈值</span><span>' + c.alert_days + ' 天</span>' +
      '<span class="k">Common Name</span><span>' + esc(p ? p.common_name : '—') + '</span><span class="k">SAN</span><span>' + esc(p && p.dns_names ? p.dns_names.join(', ') : '—') + '</span><span class="k">签发者</span><span>' + esc(p ? p.issuer : '—') + '</span>' +
      '<span class="k">生效 / 到期</span><span>' + esc(p ? p.not_before : '—') + ' → ' + esc(p ? p.not_after : '—') + '</span><span class="k">SHA256</span><span><code>' + esc(p ? p.fingerprint.slice(0, 32) : '—') + '…</code></span></div>' +
      '<div class="row" style="margin-top:16px"><button class="btn primary" data-act="cert-renew">强制续签</button><button class="btn" data-act="cert-reload">重建证书管理器</button><button class="btn" data-act="cert-webhook-test">测试告警 Webhook</button></div></div>';
    const form = '<form data-form="cert-settings"><div class="card"><div class="card-head"><h3>证书设置</h3><div class="desc">auto = ACME 自动签发/续签；manual = 自上传；selfsigned = 自签；off = 仅 HTTP</div></div>' +
      '<div class="grid g2"><div><label class="f">证书模式</label><select id="mode">' + ['auto', 'manual', 'selfsigned', 'off'].map(m => '<option ' + (c.mode === m ? 'selected' : '') + '>' + m + '</option>').join('') + '</select></div>' +
      '<div><label class="f">ACME 邮箱</label><input id="acme_email" value="' + attr(c.acme_email) + '" placeholder="admin@example.com"></div>' +
      '<div><label class="f">ACME 目录 URL</label><input id="acme_directory" value="' + attr(c.acme_directory) + '"></div>' +
      '<div><label class="f">过期告警阈值（天）</label><input id="alert_days" type="number" min="1" value="' + c.alert_days + '"></div>' +
      '<div><label class="f">自动续签提前（天）</label><input id="renew_before_days" type="number" min="1" max="60" value="' + (S.cache.cert.renew_before_days || 30) + '"></div>' +
      '<div><label class="f">告警 Webhook</label><input id="alert_webhook" value="' + attr(c.alert_webhook || '') + '" placeholder="https://..."></div></div>' +
      '<div class="hint">切换模式后需重启服务才能让 HTTPS 监听器切换；auto 模式证书在首次 HTTPS 请求时签发，需 80/443 端口可达。</div>' +
      '<button class="btn primary" type="submit" style="margin-top:14px">' + t('save') + '</button></div></form>';
    const upload = '<form data-form="cert-upload"><div class="card"><div class="card-head"><h3>手动上传证书（manual 模式）</h3></div>' +
      '<label class="f">证书链 PEM</label><textarea id="cert_pem" rows="5" placeholder="-----BEGIN CERTIFICATE-----"></textarea>' +
      '<label class="f">私钥 PEM</label><textarea id="key_pem" rows="5" placeholder="-----BEGIN PRIVATE KEY-----"></textarea>' +
      '<button class="btn primary" type="submit" style="margin-top:12px">安装证书</button></div></form>';
    const list = '<div class="card"><div class="card-head"><h3>已识别证书</h3><span class="badge info">' + c.certs.length + '</span></div><div class="tbl-wrap"><table><thead><tr><th>文件</th><th>CN</th><th>到期</th><th>剩余</th><th>签发者</th></tr></thead><tbody>' +
      (c.certs.length ? c.certs.map(x => '<tr><td>' + esc(x.file) + '</td><td>' + esc(x.common_name) + '</td><td>' + esc(x.not_after) + '</td><td>' + x.days_left + 'd</td><td>' + esc(x.issuer) + '</td></tr>').join('') : '<tr><td colspan="5" class="muted">' + t('no_data') + '</td></tr>') + '</tbody></table></div><div class="hint">缓存目录：' + esc(c.cache_dir) + '</div></div>';
    el('page').innerHTML = head(t('cert'), 'ACME 自动签发与续签 · 过期告警', '<button class="btn" data-act="refresh">' + t('refresh') + '</button>') + info + '<div class="grid g2">' + form + upload + '</div>' + list;
  };

  PAGES.scripts = async function () {
    const d = await api('/api/scripts');
    const items = d.items;
    if (!items.some(p => p.id === S.scriptID)) S.scriptID = items.length ? items[0].id : '';
    const p = items.find(x => x.id === S.scriptID) || {};
    const opts = items.map(x => '<option value="' + attr(x.id) + '" ' + (x.id === S.scriptID ? 'selected' : '') + '>' + esc(x.name) + ' (' + esc(x.id.slice(0, 8)) + ')</option>').join('');
    const info = '<div class="card"><div class="card-head"><div><h3>本地缓存</h3><div class="desc">客户端执行的脚本由本站直接返回，不做别名或跳转</div></div><span class="badge ' + (p.last_error ? 'danger' : 'ok') + '">' + (p.last_error ? '同步失败' : '就绪') + '</span></div>' +
      '<div class="kv"><span class="k">Profile ID</span><span><code>' + esc(p.id) + '</code></span><span class="k">SHA256</span><span><code>' + esc(p.content_hash || '未同步') + '</code></span>' +
      '<span class="k">大小 / 同步时间</span><span>' + (p.content_size || 0) + ' B · ' + fmt(p.fetched_at) + '</span><span class="k">固定哈希 / 校验</span><span>' + esc(p.expected_hash || '跟随上游') + ' · ' + (p.verify_hash ? '开启' : '关闭') + '</span>' +
      '<span class="k">最近错误</span><span class="' + (p.last_error ? 'danger' : '') + '">' + esc(p.last_error || '—') + '</span></div>' +
      '<div class="row" style="margin-top:14px"><button class="btn primary" data-act="script-sync">立即同步上游</button><button class="btn" data-act="script-preview">预览引导脚本</button><button class="btn" data-act="script-view">查看缓存内容</button><button class="btn" data-act="script-paste">粘贴/替换内容</button><button class="btn danger" data-act="script-delete">' + t('del') + '</button></div></div>';
    const form = '<form data-form="script-settings"><div class="card"><div class="card-head"><h3>Profile 设置</h3><div class="desc">上游 URL 每行一个；固定哈希留空表示跟随上游并自动锁定</div></div>' +
      '<div class="grid g2"><div><label class="f">名称</label><input id="name" value="' + attr(p.name) + '"></div><div><label class="f">品牌名</label><input id="brand_name" value="' + attr(p.brand_name) + '"></div>' +
      '<div><label class="f">帮助页 URL</label><input id="help_url" value="' + attr(p.help_url) + '"></div><div><label class="f">自动同步 Cron</label><input id="sync_cron" value="' + attr(p.sync_cron) + '" placeholder="0 */6 * * *"></div></div>' +
      '<label class="f">上游 URL（每行一个）</label><textarea id="upstream_urls" rows="4">' + esc((p.upstream_urls || []).join('\n')) + '</textarea>' +
      '<label class="f">固定 SHA256（留空 = 跟随上游）</label><input id="expected_hash" value="' + attr(p.expected_hash) + '">' +
      '<div class="row"><label class="chk"><input type="checkbox" id="verify_hash" ' + (p.verify_hash ? 'checked' : '') + '>客户端校验哈希</label><label class="chk"><input type="checkbox" id="auto_sync" ' + (p.auto_sync ? 'checked' : '') + '>定时自动同步</label></div>' +
      '<label class="f">引导脚本模板（留空 = 内置默认）</label><textarea id="template" rows="8">' + esc(p.template || '') + '</textarea>' +
      '<div class="row" style="margin-top:10px"><button class="btn sm" type="button" data-act="template-load">载入内置模板</button><button class="btn sm" type="button" data-act="template-clear">恢复默认（清空）</button></div>' +
      '<button class="btn primary" type="submit" style="margin-top:14px">' + t('save') + '</button></div></form>';
    el('page').innerHTML = head(t('scripts'), '上游拉取 · 哈希锁定 · bootstrap 渲染',
      '<select id="script-select" style="width:auto;min-width:220px">' + opts + '</select><button class="btn primary" data-act="script-new">+ ' + t('add') + '</button><button class="btn" data-act="refresh">' + t('refresh') + '</button>') + info + form;
    $('#script-select').addEventListener('change', e => { S.scriptID = e.target.value; PAGES.scripts(); });
  };

  PAGES.users = async function () {
    const d = await api('/api/users');
    const sec = await api('/api/security');
    const rows = d.items.map(u => '<tr><td><b>' + esc(u.username) + '</b></td><td>' + esc(u.role) + '</td><td>' + badge(u.enabled, u.enabled ? t('enabled') : t('disabled')) + '</td><td>' + (u.totp_enabled ? '<span class="badge ok">2FA</span>' : '<span class="badge">—</span>') + '</td><td>' + fmt(u.last_login_at) + '</td><td>' + esc(u.last_login_ip || '—') + '</td><td class="row">' +
      '<button class="btn sm" data-act="user-edit" data-id="' + attr(u.id) + '">' + t('edit') + '</button><button class="btn sm danger" data-act="user-delete" data-id="' + attr(u.id) + '">' + t('del') + '</button></td></tr>').join('');
    const account = '<div class="card"><div class="card-head"><h3>当前账号 · ' + esc(S.user.username) + '</h3></div>' +
      '<form data-form="user-password"><label class="f">原密码</label><input id="old_password" type="password" required><label class="f">新密码（至少 8 位）</label><input id="new_password" type="password" required><button class="btn primary" type="submit" style="margin-top:12px">修改密码</button></form>' +
      '<div class="sep"></div><div class="row"><button class="btn" data-act="2fa-setup">' + (S.user.totp_enabled ? '重新绑定 2FA' : '绑定 2FA') + '</button>' + (S.user.totp_enabled ? '<button class="btn danger" data-act="2fa-disable">解绑 2FA</button>' : '') + '</div>' +
      '<div class="hint">支持 Google Authenticator / Microsoft Authenticator 等 TOTP 应用。</div></div>';
    const security = '<form data-form="security"><div class="card"><div class="card-head"><h3>' + t('security_settings') + '</h3></div>' +
      '<div class="grid g2"><div><label class="f">会话时长（小时）</label><input id="session_hours" type="number" min="1" value="' + sec.session_hours + '"></div><div><label class="f">最大失败次数</label><input id="max_failures" type="number" min="1" value="' + sec.max_failures + '"></div>' +
      '<div><label class="f">锁定时长（分钟）</label><input id="lock_minutes" type="number" min="1" value="' + sec.lock_minutes + '"></div><div><label class="f">JWT Secret</label><input value="' + attr(sec.jwt_secret) + '" disabled></div></div>' +
      '<label class="chk"><input type="checkbox" id="enforce_2fa" ' + (sec.enforce_2fa ? 'checked' : '') + '>强制所有账号启用 2FA</label>' +
      '<label class="chk"><input type="checkbox" id="rotate_jwt_secret">保存时轮换 JWT Secret（所有会话立即失效）</label>' +
      '<button class="btn primary" type="submit">' + t('save') + '</button></div></form>';
    el('page').innerHTML = head(t('users'), '账号 / 角色 / 2FA / 登录锁定', '<button class="btn primary" data-act="user-new">+ ' + t('add') + '</button><button class="btn" data-act="refresh">' + t('refresh') + '</button>') +
      '<div class="card"><div class="card-head"><h3>管理员列表</h3><span class="badge info">' + d.items.length + '</span></div><div class="tbl-wrap"><table><thead><tr><th>用户名</th><th>' + t('role') + '</th><th>' + t('status') + '</th><th>2FA</th><th>最后登录</th><th>IP</th><th>' + t('actions') + '</th></tr></thead><tbody>' + (rows || '<tr><td colspan="7" class="muted">' + t('no_data') + '</td></tr>') + '</tbody></table></div></div>' +
      '<div class="grid g2">' + account + security + '</div>';
  };

  PAGES.settings = async function () {
    const st = await api('/api/settings');
    const sys = await api('/api/system/info');
    const logs = await api('/api/logs/' + S.logKind + '?limit=80');
    const siteForm = '<form data-form="site-settings"><div class="card"><div class="card-head"><h3>' + t('site_settings') + '</h3></div>' +
      '<div class="grid g2"><div><label class="f">站点名称</label><input id="site_name" value="' + attr(st.site_name) + '"></div><div><label class="f">帮助页 URL</label><input id="homepage_url" value="' + attr(st.homepage_url) + '"></div>' +
      '<div><label class="f">时区</label><input id="time_zone" value="' + attr(st.time_zone) + '"></div><div><label class="f">日志级别</label><input id="log_level" value="' + attr(st.log_level) + '"></div></div>' +
      '<label class="chk"><input type="checkbox" id="strict_host" ' + (st.strict_host ? 'checked' : '') + '>严格 Host 校验</label><label class="chk"><input type="checkbox" id="show_public_page" ' + (st.show_public_page ? 'checked' : '') + '>浏览器访问根路径显示说明页（irm 仍返回纯脚本）</label>' +
      '<button class="btn primary" type="submit">' + t('save') + '</button></div></form>';
    const backup = '<div class="card"><div class="card-head"><h3>' + t('backup') + '</h3></div><div class="row"><button class="btn" data-act="backup">生成备份</button><button class="btn" data-act="export">导出 state.json</button><button class="btn" data-act="restore">导入恢复</button><button class="btn" data-act="cert-reload">重建证书管理器</button></div>' +
      '<div class="hint">备份含密码哈希与 JWT Secret，请妥善保管。导入会覆盖当前全部配置。</div></div>';
    const info = '<div class="card"><div class="card-head"><h3>' + t('system') + '</h3></div><div class="kv"><span class="k">版本</span><span>' + esc(sys.version) + ' / ' + esc(sys.go) + '</span><span class="k">平台</span><span>' + esc(sys.os + '/' + sys.arch) + ' · ' + esc(sys.hostname) + '</span>' +
      '<span class="k">数据目录</span><span><code>' + esc(sys.data_dir) + '</code></span><span class="k">启动时间</span><span>' + fmt(sys.started_at) + '</span></div>' +
      '<div class="tag-list">' + sys.endpoints.map(e => '<span class="badge">' + esc(e) + '</span>').join('') + '</div></div>';
    const logCard = '<div class="card"><div class="card-head"><h3>日志</h3><div class="row"><button class="btn sm" data-act="logs" data-id="audit">审计</button><button class="btn sm" data-act="logs" data-id="access">访问</button><button class="btn sm" data-act="refresh">' + t('refresh') + '</button></div></div>' +
      '<div class="tbl-wrap" style="max-height:360px;overflow:auto"><table><thead><tr><th>时间</th><th>' + (S.logKind === 'access' ? 'IP / Host' : '事件') + '</th><th>' + (S.logKind === 'access' ? '路径' : '操作者') + '</th><th>详情</th></tr></thead><tbody>' +
      (logs.items.length ? logs.items.map(x => '<tr><td>' + fmt(x.ts) + '</td><td>' + esc(S.logKind === 'access' ? (x.ip || '') + ' ' + (x.host || '') : (x.event || '')) + '</td><td>' + esc(S.logKind === 'access' ? (x.path || '') : (x.actor || '')) + '</td><td class="muted">' + esc(String(S.logKind === 'access' ? ((x.method || '') + ' ' + (x.code || '') + ' ' + (x.ua || '').slice(0, 40)) : (x.detail || '')).slice(0, 100)) + '</td></tr>').join('') : '<tr><td colspan="4" class="muted">' + t('no_data') + '</td></tr>') + '</tbody></table></div></div>';
    el('page').innerHTML = head(t('settings'), '站点 / 备份 / 系统信息 / 日志', '<button class="btn" data-act="refresh">' + t('refresh') + '</button>') + '<div class="grid g2">' + siteForm + backup + '</div>' + info + logCard;
  };

  // ---------- actions ----------
  const ACTIONS = {
    'toggle-theme': () => { S.theme = S.theme === 'dark' ? 'light' : 'dark'; applyTheme(); },
    'toggle-lang': () => { S.lang = S.lang === 'zh' ? 'en' : 'zh'; applyLang(); },
    burger: () => el('sidebar').classList.toggle('open'),
    'close-modal': () => closeModal(),
    'confirm-yes': () => { const cb = confirmCB; confirmCB = null; closeModal(); if (cb) cb(); },
    logout: async () => { await post('/api/auth/logout'); S.user = null; showLogin(); },
    nav: (b, id) => navigate(id),
    refresh: () => navigate(S.page),
    copy: (b) => { const v = b.dataset.copy || ''; navigator.clipboard.writeText(v).then(() => toast('已复制'), () => toast('复制失败', true)); },
    logs: (b, id) => { S.logKind = id; PAGES.settings(); },

    'domain-new': async () => {
      const prof = (S.cache.profiles || (await api('/api/scripts')).items);
      modal('新增域名', '<form data-form="domain-new"><label class="f">域名（不含协议/端口）</label><input id="name" required placeholder="act.example.com">' +
        '<label class="f">备注</label><input id="note"><label class="f">脚本档</label><select id="script_id">' + prof.map(p => '<option value="' + attr(p.id) + '">' + esc(p.name) + '</option>').join('') + '</select>' +
        '<label class="chk"><input type="checkbox" id="primary">设为主域名</label><button class="btn primary wide" type="submit">' + t('save') + '</button></form>');
    },
    'domain-edit': async (b, id) => {
      const d = (await api('/api/domains')).items.find(x => x.id === id);
      const prof = (await api('/api/scripts')).items;
      modal('编辑域名 · ' + d.name, '<form data-form="domain-edit" data-id="' + attr(id) + '"><label class="f">域名</label><input id="name" value="' + attr(d.name) + '" required>' +
        '<label class="f">备注</label><input id="note" value="' + attr(d.note) + '"><label class="f">脚本档</label><select id="script_id">' + prof.map(p => '<option value="' + attr(p.id) + '" ' + (p.id === d.script_id ? 'selected' : '') + '>' + esc(p.name) + '</option>').join('') + '</select>' +
        '<label class="chk"><input type="checkbox" id="enabled" ' + (d.enabled ? 'checked' : '') + '>启用</label><button class="btn primary wide" type="submit">' + t('save') + '</button></form>');
    },
    'domain-primary': (b, id) => confirmBox('将该域名设为主域名？引导脚本下载地址会随之切换。', async () => { await post('/api/domains/' + id + '/primary'); toast(t('saved')); PAGES.domains(); }),
    'domain-delete': (b, id) => confirmBox('删除该域名？', async () => { await del('/api/domains/' + id); toast(t('done')); PAGES.domains(); }),

    'cert-renew': (b) => confirmBox('强制续签会清空 ACME 缓存，下一次 HTTPS 请求时重新签发。继续？', async () => { const r = await post('/api/cert/renew'); toast(r.message); PAGES.cert(); }),
    'cert-reload': async () => { const r = await post('/api/system/reload-cert'); toast(r.message); },
    'cert-webhook-test': async () => { await post('/api/cert/webhook/test'); toast('Webhook 已送达'); },

    'script-new': () => modal('新增脚本档', '<form data-form="script-new"><label class="f">名称</label><input id="name" required placeholder="MAS All-In-One v2"><button class="btn primary wide" type="submit">' + t('save') + '</button></form>'),
    'script-delete': () => confirmBox('删除当前脚本档？', async () => { await del('/api/scripts/' + S.scriptID); S.scriptID = ''; toast(t('done')); PAGES.scripts(); }),
    'script-sync': async b => { b.disabled = true; b.textContent = '同步中…'; try { const r = await post('/api/scripts/' + S.scriptID + '/sync'); toast('同步完成 ' + r.hash.slice(0, 16)); } finally { PAGES.scripts(); } },
    'script-preview': async () => { const r = await api('/api/scripts/' + S.scriptID + '/preview'); modal('引导脚本预览 · ' + S.scriptID, '<pre class="code">' + esc(r.bootstrap) + '</pre><div class="hint">GET / 或 GET /ps1 返回的内容（浏览器 Accept: text/html 时返回说明页）。</div>'); },
    'script-view': async () => { const r = await api('/api/scripts/' + S.scriptID + '/content'); modal('缓存内容 · ' + r.size + ' B', '<pre class="code">' + esc(r.content) + '</pre>'); },
    'script-paste': () => modal('粘贴 / 替换脚本内容', '<form data-form="script-content"><label class="f">完整脚本内容（.cmd / .ps1）</label><textarea id="content" rows="14" placeholder="@:: ..."></textarea><div class="hint">若已固定 SHA256，内容必须与该哈希一致；未固定则以新内容哈希为准。</div><button class="btn primary wide" type="submit">写入本地缓存</button></form>'),
    'template-load': async () => { const d = await api('/api/scripts'); const ta = el('template'); if (ta) { ta.value = d.default_template; toast('内置模板已载入编辑框，需点保存生效'); } },
    'template-clear': () => { const ta = el('template'); if (ta) { ta.value = ''; toast('已清空，保存后使用内置模板'); } },

    'user-new': () => modal('新增用户', '<form data-form="user-new"><label class="f">用户名</label><input id="username" required><label class="f">密码（至少 8 位）</label><input id="password" type="password" required><label class="f">角色</label><select id="role"><option value="viewer">viewer（只读）</option><option value="admin">admin（可写）</option></select><button class="btn primary wide" type="submit">' + t('save') + '</button></form>'),
    'user-edit': async (b, id) => {
      const u = (await api('/api/users')).items.find(x => x.id === id);
      modal('编辑 · ' + u.username, '<form data-form="user-edit" data-id="' + attr(id) + '"><label class="f">新密码（留空不改）</label><input id="password" type="password"><label class="f">角色</label><select id="role"><option value="viewer" ' + (u.role === 'viewer' ? 'selected' : '') + '>viewer</option><option value="admin" ' + (u.role === 'admin' ? 'selected' : '') + '>admin</option></select><label class="chk"><input type="checkbox" id="enabled" ' + (u.enabled ? 'checked' : '') + '>启用</label><button class="btn primary wide" type="submit">' + t('save') + '</button></form>');
    },
    'user-delete': (b, id) => confirmBox('删除该用户？', async () => { await del('/api/users/' + id); toast(t('done')); PAGES.users(); }),
    '2fa-setup': async () => {
      const r = await post('/api/auth/2fa/setup');
      modal('绑定 2FA', '<div class="row" style="gap:18px;align-items:flex-start"><img src="' + attr(r.qr) + '" alt="QR" style="width:180px;height:180px;background:#fff;border-radius:8px"><div style="flex:1"><p class="muted">用验证器扫描二维码，或手动输入密钥：</p><div class="code" style="margin:8px 0">' + esc(r.secret) + '</div><div class="hint">algorithm=SHA1 · digits=6 · period=30</div></div></div>' +
        '<form data-form="2fa-enable"><input id="secret" type="hidden" value="' + attr(r.secret) + '"><label class="f">输入 6 位验证码</label><input id="code" maxlength="6" required><button class="btn primary wide" type="submit">启用 2FA</button></form>');
    },
    '2fa-disable': () => modal('解绑 2FA', '<form data-form="2fa-disable"><label class="f">当前 6 位验证码</label><input id="code" maxlength="6" required><button class="btn danger wide" type="submit">解绑</button></form>'),

    backup: async () => { const r = await post('/api/system/backup'); toast('备份：' + r.path); },
    export: () => { window.location.href = '/api/system/export'; toast('正在下载 state.json'); },
    restore: () => modal('导入恢复', '<input type="file" id="restore-file" accept="application/json,.json"><div class="hint" style="margin-top:10px">选择此前导出的 state.json，导入后覆盖当前配置（含账号与密钥）。</div><button class="btn danger wide" data-act="restore-do">导入并覆盖</button>'),
    'restore-do': async () => {
      const f = el('restore-file');
      if (!f || !f.files.length) { toast('请先选择文件', true); return; }
      const text = await f.files[0].text();
      await api('/api/system/restore', { method: 'POST', body: text });
      closeModal(); toast('恢复完成，会话可能已失效');
      setTimeout(() => location.reload(), 900);
    }
  };

  // ---------- forms ----------
  const FORMS = {
    'domain-new': async f => {
      await post('/api/domains', { name: val(f, 'name'), note: val(f, 'note'), script_id: val(f, 'script_id'), primary: checked(f, 'primary') });
      closeModal(); toast(t('saved')); PAGES.domains();
    },
    'domain-edit': async f => {
      await put('/api/domains/' + f.dataset.id, { name: val(f, 'name'), note: val(f, 'note'), script_id: val(f, 'script_id'), enabled: checked(f, 'enabled') });
      closeModal(); toast(t('saved')); PAGES.domains();
    },
    'strict-host': async f => { await put('/api/settings', { strict_host: checked(f, 'strict_host') }); toast(t('saved')); },
    'cert-settings': async f => {
      await put('/api/cert/settings', {
        mode: val(f, 'mode'), acme_email: val(f, 'acme_email'), acme_directory: val(f, 'acme_directory'),
        alert_days: Number(val(f, 'alert_days')), renew_before_days: Number(val(f, 'renew_before_days')),
        alert_webhook: val(f, 'alert_webhook')
      });
      toast(t('saved')); PAGES.cert();
    },
    'cert-upload': async f => { await post('/api/cert/upload', { cert: el('cert_pem').value, key: el('key_pem').value }); toast('证书已安装'); PAGES.cert(); },
    'script-new': async f => { const r = await post('/api/scripts', { name: val(f, 'name') }); S.scriptID = r.id; closeModal(); toast(t('saved')); PAGES.scripts(); },
    'script-settings': async f => {
      await put('/api/scripts/' + S.scriptID, {
        name: val(f, 'name'), brand_name: val(f, 'brand_name'), help_url: val(f, 'help_url'),
        sync_cron: val(f, 'sync_cron'), upstream_urls: el('upstream_urls').value.split('\n'),
        expected_hash: val(f, 'expected_hash'), verify_hash: checked(f, 'verify_hash'),
        auto_sync: checked(f, 'auto_sync'), template: el('template').value
      });
      toast(t('saved')); PAGES.scripts();
    },
    'script-content': async f => { await post('/api/scripts/' + S.scriptID + '/content', { content: el('content').value }); closeModal(); toast('已写入本地缓存'); PAGES.scripts(); },
    'user-new': async f => { await post('/api/users', { username: val(f, 'username'), password: val(f, 'password'), role: val(f, 'role') }); closeModal(); toast(t('saved')); PAGES.users(); },
    'user-edit': async f => {
      const body = { role: val(f, 'role'), enabled: checked(f, 'enabled') };
      const pw = val(f, 'password'); if (pw) body.password = pw;
      await put('/api/users/' + f.dataset.id, body); closeModal(); toast(t('saved')); PAGES.users();
    },
    'user-password': async f => { await post('/api/auth/password', { old_password: val(f, 'old_password'), new_password: val(f, 'new_password') }); f.reset(); toast('密码已修改'); },
    security: async f => {
      await put('/api/security', {
        session_hours: Number(val(f, 'session_hours')), max_failures: Number(val(f, 'max_failures')),
        lock_minutes: Number(val(f, 'lock_minutes')), enforce_2fa: checked(f, 'enforce_2fa'),
        rotate_jwt_secret: checked(f, 'rotate_jwt_secret')
      });
      toast(t('saved')); PAGES.users();
    },
    '2fa-enable': async f => { await post('/api/auth/2fa/enable', { secret: val(f, 'secret'), code: val(f, 'code') }); S.user.totp_enabled = true; closeModal(); toast('2FA 已启用'); PAGES.users(); },
    '2fa-disable': async f => { await post('/api/auth/2fa/disable', { code: val(f, 'code') }); S.user.totp_enabled = false; closeModal(); toast('2FA 已解绑'); PAGES.users(); },
    'site-settings': async f => {
      await put('/api/settings', {
        site_name: val(f, 'site_name'), homepage_url: val(f, 'homepage_url'), time_zone: val(f, 'time_zone'),
        log_level: val(f, 'log_level'), strict_host: checked(f, 'strict_host'), show_public_page: checked(f, 'show_public_page')
      });
      toast(t('saved')); PAGES.settings();
    }
  };

  document.addEventListener('click', async e => {
    const b = e.target.closest('[data-act]');
    if (!b) return;
    const fn = ACTIONS[b.dataset.act];
    if (!fn) return;
    e.preventDefault();
    try { await fn(b, b.dataset.id, b.dataset.v); } catch (err) { toast(err.message || String(err), true); }
  });
  document.addEventListener('submit', async e => {
    const f = e.target.closest('[data-form]');
    if (!f) return;
    e.preventDefault();
    const fn = FORMS[f.dataset.form];
    if (!fn) return;
    try { await fn(f); } catch (err) { toast(err.message || String(err), true); }
  });
  el('modal').addEventListener('click', e => { if (e.target === el('modal')) closeModal(); });

  // ---------- init ----------
  applyTheme(); applyStatic();
  api('/api/auth/me').then(me => { S.user = me; showApp(); }).catch(() => showLogin());
})();

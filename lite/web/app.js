(() => {
  const $ = (id) => document.getElementById(id);
  const state = {
    results: [],
    tasks: [], tasksFilter: 'all', taskPage: 1, taskPageSize: 20, taskSel: new Set(),
    files: [], rules: [], probing: false,
  };

  // ---------- 小工具 ----------
  const fmtSize = (n) => {
    if (!n || n <= 0) return '-';
    const u = ['B', 'KB', 'MB', 'GB', 'TB'];
    let i = 0, v = n;
    while (v >= 1024 && i < u.length - 1) { v /= 1024; i++; }
    return (i === 0 ? v.toFixed(0) : v.toFixed(1)) + ' ' + u[i];
  };
  const fmtSpeed = (n) => (n > 0 ? fmtSize(n) + '/s' : '-');
  const fmtTime = (s) => {
    if (!isFinite(s) || s <= 0) return '-';
    s = Math.round(s);
    const m = Math.floor(s / 60), r = s % 60;
    return (m > 0 ? m + '分' : '') + r + '秒';
  };
  const esc = (s) => String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

  let toastTimer = null;
  const toast = (msg, bad) => {
    const el = $('toast');
    el.textContent = msg;
    el.className = 'toast show' + (bad ? ' bad' : '');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { el.className = 'toast'; }, 2600);
  };

  const api = async (url, opt) => {
    const res = await fetch(url, opt);
    let data = null;
    try { data = await res.json(); } catch (e) { data = { ok: false, error: '服务返回了非 JSON 响应（HTTP ' + res.status + '）' }; }
    if (!res.ok && data && !data.error) data.error = 'HTTP ' + res.status;
    return data;
  };
  const postJSON = (url, body) => api(url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });

  const copyText = async (text) => {
    try { if (navigator.clipboard && window.isSecureContext) { await navigator.clipboard.writeText(text); return true; } } catch (e) {}
    try {
      const ta = document.createElement('textarea');
      ta.value = text; ta.setAttribute('readonly', '');
      ta.style.position = 'fixed'; ta.style.top = '-2000px'; ta.style.opacity = '0';
      document.body.appendChild(ta); ta.select(); ta.setSelectionRange(0, text.length);
      const ok = document.execCommand('copy'); document.body.removeChild(ta); return ok;
    } catch (e) { return false; }
  };

  // ---------- 标签页 / 主题 ----------
  const PAGE_META = {
    parse: ['解析', '粘贴链接，解析出可下载的媒体', '解析模块'],
    tasks: ['任务', '下载队列、实时速度与传输进度', '任务模块'],
    files: ['文件', '本地媒体库，播放、转码与管理', '文件模块'],
    settings: ['设置', '下载偏好、网络规则与解析工具', '设置模块'],
  };

  function switchTab(name) {
    document.querySelectorAll('#mainTabs .nav-item').forEach((b) => {
      const active = b.dataset.nav === name;
      b.classList.toggle('on', active);
      active ? b.setAttribute('aria-current', 'page') : b.removeAttribute('aria-current');
    });
    document.querySelectorAll('main .panel').forEach((p) => { p.hidden = p.dataset.panel !== name; });
    const meta = PAGE_META[name];
    if (meta) {
      $('pageTitle').textContent = meta[0];
      $('pageSub').textContent = meta[1];
      $('pageKicker').textContent = meta[2];
      document.title = meta[0] + ' · GoMP4';
    }
    window.scrollTo({ top: 0 });
  }

  function applyTheme(dark) {
    document.documentElement.dataset.theme = dark ? 'dark' : 'light';
    $('btnTheme').setAttribute('aria-pressed', String(dark));
    document.querySelector('meta[name="theme-color"]').content = dark ? '#0a0908' : '#f2efe9';
    try { localStorage.setItem('vdl-theme', dark ? 'dark' : 'light'); } catch (e) {}
  }

  function initTheme() {
    let saved = '';
    try { saved = localStorage.getItem('vdl-theme') || ''; } catch (e) {}
    applyTheme(saved ? saved === 'dark' : true);
  }

  // ---------- 表单取值 ----------
  const proxyValue = () => {
    const m = $('proxyMode').value;
    if (m === 'custom') return $('proxyUrl').value.trim() || 'none';
    return m;
  };
  const formPayload = () => ({
    cookie: $('cookie').value.trim(),
    referer: $('referer').value.trim(),
    userAgent: $('ua').value.trim(),
    headers: $('headers').value.trim(),
    proxy: proxyValue(),
    subdir: $('subdir').value.trim(),
    deep: $('deep').checked,
  });

  // ---------- 健康 ----------
  async function loadHealth() {
    const healthPill = document.querySelector('.health-pill');
    let d;
    try { d = await api('/api/health'); } catch (e) { d = null; }
    if (!d || !d.ok) {
      $('healthText').textContent = '服务连接异常';
      healthPill.classList.add('offline');
      return;
    }
    healthPill.classList.remove('offline');
    $('healthText').textContent = '引擎运行正常';
    $('ver').textContent = 'v' + d.version;
    $('eng').textContent = 'ffmpeg ' + (d.ffmpeg ? '可用' : '未安装') + ' · yt-dlp ' + (d.ytdlp ? '可用' : '未安装');
    $('disk').textContent = '剩余 ' + fmtSize(d.diskFree);
  }

  // ---------- 解析 ----------
  function parseInput() {
    const lines = $('urls').value.split('\n').map((l) => l.trim()).filter(Boolean);
    return lines.map((line) => {
      const parts = line.split(/\s+/);
      return { url: parts[0], name: parts[1] || '', subdir: parts[2] || '' };
    });
  }

  async function probeAll(engine) {
    if (state.probing) return;
    const jobs = parseInput();
    if (!jobs.length) { toast('先填个网址', true); $('urls').focus(); return; }
    state.probing = true;
    state.results = [];
    const f = formPayload();
    const btn = engine === 'ytdlp' ? $('btnProbeYtdlp') : $('btnProbe');
    const label = btn.innerHTML;
    btn.disabled = true; btn.innerHTML = '<span class="spin"></span> 解析中';
    $('resultCard').hidden = false;
    let ok = 0, bad = 0, usedRule = '';
    try {
      for (let i = 0; i < jobs.length; i++) {
        const job = jobs[i];
        $('probeHint').textContent = `解析中 ${i + 1}/${jobs.length}：${job.url}`;
        const body = Object.assign({ url: job.url, engine: engine || '' }, f);
        delete body.subdir;
        let d;
        try { d = await postJSON('/api/probe', body); } catch (e) { d = { ok: false, error: e.message }; }
        if (d && d.ok) {
          ok++;
          if (d.usedRule) {
            usedRule = d.usedRule;
            if (!$('headers').value.trim() && d.headersUsed) $('headers').value = d.headersUsed;
          }
          state.results.push({ url: job.url, name: job.name, subdir: job.subdir, title: (d.page && d.page.title) || '', error: '', items: d.items || [] });
        } else {
          bad++;
          state.results.push({ url: job.url, name: job.name, subdir: job.subdir, title: '', error: (d && d.error) || '解析失败', items: [] });
        }
        renderResults();
      }
    } catch (e) {
      toast('解析中断：' + (e && e.message ? e.message : e), true);
    } finally {
      // 无论中间抛什么，都要把状态和按钮还原，否则这个页面会一直卡在「解析中」
      state.probing = false;
      btn.disabled = false; btn.innerHTML = label;
    }
    $('probeHint').textContent = usedRule
      ? `完成：${ok} 条有效${bad ? '，' + bad + ' 条无效' : ''}（已自动套用 ${usedRule} 的请求头）`
      : `完成：${ok} 条有效${bad ? '，' + bad + ' 条无效' : ''}`;
    loadHealth();
  }

  const kindLabel = (k) => ({ hls: 'HLS', dash: 'DASH', mux: '视频+音频', video: '视频', audio: '音频', ytdlp: 'yt-dlp' }[k] || k);
  // 结果排序：可选清晰度的排最前，普通条目居中，DRM 下不了的沉底
  const itemRank = (it) => (it.variants && it.variants.length ? 0 : it.drm ? 2 : 1);

  function renderResults() {
    $('resultCard').hidden = state.results.length === 0;
    const box = $('results');
    if (!state.results.length) { box.innerHTML = ''; updateBatchCount(); return; }
    let okCount = 0, badCount = 0;
    const html = state.results.map((g, gi) => {
      if (g.error) {
        badCount++;
        return `<div class="group err"><h3>解析失败</h3><div class="src">${esc(g.url)}</div><div class="err">${esc(g.error)}</div></div>`;
      }
      okCount++;
      g.items.sort((a, b) => itemRank(a) - itemRank(b));
      const rows = g.items.map((it, ii) => {
        const key = gi + '-' + ii;
        const drm = it.drm ? '<span class="kind drm">DRM</span>' : '';
        const name = it.name || (it.url || '').split('/').pop() || '(未命名)';
        let variants = '';
        if (it.variants && it.variants.length) {
          const top = it.variants[0];
          variants = '<select data-variant="' + key + '" style="max-width:210px">' +
            '<option value="">自动（最高可用 ' + esc(top.height ? top.height + 'P' : (top.label || '')) + '）</option>' +
            it.variants.map((v, vi) => `<option value="${esc(v.url)}">${esc(v.label || ('档位 ' + (vi + 1)))}</option>`).join('') +
            '</select>';
        }
        const disable = it.drm ? 'disabled title="受 DRM 保护"' : '';
        const note = [it.note, it.drm].filter(Boolean).map(esc).join('，');
        return `<tr>
          <td style="width:34px"><input class="sel" type="checkbox" data-pick="${key}" checked></td>
          <td><span class="kind ${esc(it.kind)}">${esc(kindLabel(it.kind))}</span>${drm}</td>
          <td><div>${esc(name)}</div><div class="url">${esc(note || it.url)}</div></td>
          <td class="num hide-sm">${it.height ? esc(it.height + 'p') : '-'}</td>
          <td class="num">${it.size > 0 ? fmtSize(it.size) : (it.segments ? it.segments + ' 片' : '-')}</td>
          <td><div style="display:flex;align-items:center;flex-wrap:wrap;gap:6px">${variants}
            <input type="text" class="namein" data-name="${key}" value="${esc(name)}" title="可以改成品文件名" ${disable}>
            <button class="primary" data-dl="${key}" ${disable}>下载</button>
            <button class="link" data-copy="${key}" title="复制这条媒体的真实地址">复制地址</button>
          </div></td></tr>`;
      }).join('');
      return `<div class="group">
        <h3>${esc(g.title || g.url)}${g.subdir ? ' <span class="hint">→ ' + esc(g.subdir) + '</span>' : ''}</h3>
        <div class="src">${esc(g.url)}</div>
        ${g.items.length
          ? `<table><thead><tr><th></th><th>类型</th><th>文件</th><th class="hide-sm">分辨率</th><th>大小</th><th>操作</th></tr></thead><tbody>${rows}</tbody></table>`
          : '<div class="empty">这个页面里没找到可下载的媒体</div>'}
      </div>`;
    }).join('');
    box.innerHTML = html;
    $('validStat').textContent = `${okCount} 条有效${badCount ? `，${badCount} 条无效` : ''}`;
    updateBatchCount();
  }

  const getItem = (key) => {
    const [gi, ii] = key.split('-').map(Number);
    const g = state.results[gi];
    return g && g.items[ii] ? { g, it: g.items[ii] } : null;
  };
  const pickedKeys = () => Array.from(document.querySelectorAll('[data-pick]')).filter((el) => el.checked).map((el) => el.dataset.pick);
  const updateBatchCount = () => { $('btnBatchDownload').textContent = '批量下载（' + pickedKeys().length + '）'; };

  function downloadPayload(key) {
    const found = getItem(key);
    if (!found) return null;
    const { g, it } = found;
    const nameEl = document.querySelector('[data-name="' + key + '"]');
    const sel = document.querySelector('[data-variant="' + key + '"]');
    const f = formPayload();
    return {
      url: it.url,
      kind: (it.kind === 'video' || it.kind === 'audio') ? 'file' : it.kind,
      variant: sel ? sel.value : '',
      name: (nameEl && nameEl.value.trim()) || it.name || '',
      audioUrl: it.audioUrl || '',
      format: it.format || '',
      referer: it.referer || f.referer,
      cookie: f.cookie, userAgent: f.userAgent,
      headers: f.headers, proxy: f.proxy,
      subdir: g.subdir || f.subdir,
    };
  }

  async function downloadOne(key) {
    const body = downloadPayload(key);
    if (!body) return false;
    const d = await postJSON('/api/download', body);
    if (!d || !d.ok) { toast((d && d.error) || '下载失败', true); return false; }
    return true;
  }

  async function batchDownload() {
    const keys = pickedKeys();
    if (!keys.length) { toast('先勾选要下的条目', true); return; }
    let ok = 0;
    for (const k of keys) { if (await downloadOne(k)) ok++; }
    toast(`已加入 ${ok} 个任务`);
    pollTasks();
    switchTab('tasks');
  }

  // ---------- 任务 ----------
  const stateText = { queued: '排队', running: '下载中', paused: '已暂停', done: '完成', failed: '失败', canceled: '已取消', interrupted: '已中断' };
  const stateGroup = (s) => (s === 'running' || s === 'queued') ? 'active' : (s === 'done' ? 'done' : 'failed');
  let tabSig = '';

  function renderTaskTabs() {
    const counts = { all: state.tasks.length, active: 0, done: 0, failed: 0 };
    state.tasks.forEach((t) => { counts[stateGroup(t.state)]++; });
    const sig = [counts.all, counts.active, counts.done, counts.failed, state.tasksFilter].join('/');
    if (sig === tabSig) return;
    tabSig = sig;
    const tabs = [['all', '全部'], ['active', '进行中'], ['done', '已完成'], ['failed', '失败/中断']];
    $('taskTabs').innerHTML = tabs.map(([k, label]) =>
      `<button data-tab="${k}" class="${state.tasksFilter === k ? 'on' : ''}">${label} ${counts[k] || 0}</button>`).join('');
    $('statTaskTotal').textContent = counts.all;
    $('statTaskActive').textContent = counts.active;
    $('statTaskDone').textContent = counts.done;
    const badge = $('taskBadge');
    if (counts.active > 0) { badge.textContent = String(counts.active); badge.hidden = false; }
    else { badge.hidden = true; }
  }

  const filteredTasks = () => state.tasksFilter === 'all' ? state.tasks : state.tasks.filter((t) => stateGroup(t.state) === state.tasksFilter);

  let pollBusy = false;
  async function pollTasks() {
    if (pollBusy) return;
    pollBusy = true;
    try {
      const d = await api('/api/tasks');
      if (!d || !d.ok) return;
      state.tasks = d.tasks || [];
      renderTaskTabs();
      renderTasks();
      schedulePoll(state.tasks.some((t) => t.state === 'running' || t.state === 'queued'));
    } finally {
      pollBusy = false;
    }
  }

  const taskEls = new Map();
  let taskSig = '';

  const progressOf = (t) => t.total > 0
    ? Math.min(100, Math.round(t.done * 100 / t.total))
    : (t.segTotal ? Math.round(t.segDone * 100 / t.segTotal) : 0);

  function taskSignature(page) {
    return page.map((t) => [t.id, t.state, t.name, t.url, t.err ? 1 : 0, t.note ? 1 : 0,
      t.path ? 1 : 0, state.taskSel.has(t.id) ? 1 : 0].join('\u0001')).join('\u0002');
  }

  function setText(node, text) {
    if (node && node.textContent !== text) node.textContent = text;
  }

  // 只更新进度类字段：不重建 DOM，勾选、详情展开、滚动位置都不受影响。
  function paintTasks(page) {
    page.forEach((t) => {
      const el = taskEls.get(t.id);
      if (!el) return;
      const pct = progressOf(t);
      const width = pct + '%';
      if (el.bar && el.bar.style.width !== width) el.bar.style.width = width;
      setText(el.pct, pct + '%');
      const active = t.state === 'running' || t.state === 'queued';
      const left = (active && t.speed > 0 && t.total > 0) ? fmtTime((t.total - t.done) / t.speed) : '-';
      setText(el.size, fmtSize(t.done) + (t.total > 0 ? ' / ' + fmtSize(t.total) : ''));
      setText(el.speed, active ? fmtSpeed(t.speed) : '');
      setText(el.left, active ? '剩余 ' + left : '');
      setText(el.segs, t.segTotal ? '分片 ' + t.segDone + '/' + t.segTotal : '');
      setText(el.note, t.note && !t.err ? t.note : '');
    });
  }

  function renderTasks() {
    const list = filteredTasks();
    const size = state.taskPageSize;
    const pages = Math.max(1, Math.ceil(list.length / size));
    if (state.taskPage > pages) state.taskPage = pages;
    const start = (state.taskPage - 1) * size;
    const page = list.slice(start, start + size);
    $('taskPageInfo').textContent = list.length ? `第 ${state.taskPage}/${pages} 页 · 共 ${list.length} 条` : '';
    const box = $('tasks');
    if (!list.length) {
      taskSig = 'empty';
      taskEls.clear();
      box.innerHTML = '<div class="empty">' + (state.tasks.length ? '没有符合条件的任务' : '还没有任务。<b>去「解析」页贴个链接试试</b>') + '</div>';
      return;
    }
    const sig = taskSignature(page);
    if (sig === taskSig && taskEls.size) { paintTasks(page); return; }
    taskSig = sig;
    taskEls.clear();
    box.innerHTML = '<div class="tasklist">' + page.map((t) => {
      const pct = progressOf(t);
      const left = (t.speed > 0 && t.total > 0) ? fmtTime((t.total - t.done) / t.speed) : '-';
      const active = t.state === 'running' || t.state === 'queued';
      const canResume = ['paused', 'failed', 'interrupted', 'canceled'].includes(t.state);
      const actions = active
        ? `<button class="link" data-pause="${esc(t.id)}">暂停</button><button class="link danger" data-cancel="${esc(t.id)}">取消</button>`
        : (canResume
          ? `<button class="link" data-retry="${esc(t.id)}">继续</button><button class="link" data-rmtask="${esc(t.id)}">移除</button>`
          : `<button class="link" data-rmtask="${esc(t.id)}">移除</button>`);
      const detailBtn = (t.err || t.note) ? `<button class="link" data-detail="${esc(t.id)}">详情</button>` : '';
      return `<div class="task" data-tid="${esc(t.id)}">
        <div class="task-body">
        <div class="task-head">
          <input class="sel" type="checkbox" data-tsel="${esc(t.id)}" ${state.taskSel.has(t.id) ? 'checked' : ''}>
          <span class="state ${esc(t.state)}">${esc(stateText[t.state] || t.state)}</span>
          <span class="task-name" title="${esc(t.name || t.url)}">${esc(t.name || t.url)}</span>
          <span class="task-actions">${actions}${detailBtn}</span>
        </div>
        <div class="bar"><i data-bar style="width:${pct}%"></i></div>
        <div class="task-info">
          <span data-f="pct">${pct}%</span>
          <span data-f="size">${fmtSize(t.done)}${t.total > 0 ? ' / ' + fmtSize(t.total) : ''}</span>
          <span data-f="speed">${active ? fmtSpeed(t.speed) : ''}</span>
          <span data-f="left">${active ? '剩余 ' + left : ''}</span>
          <span data-f="segs">${t.segTotal ? '分片 ' + t.segDone + '/' + t.segTotal : ''}</span>
          ${t.note && !t.err ? `<span data-f="note">${esc(t.note)}</span>` : ''}
        </div>
        <div data-detailbox="${esc(t.id)}" hidden>
          ${t.err ? `<pre class="log">${esc(t.err)}</pre><button class="link" data-copyerr="${esc(t.id)}">复制报错</button>` : ''}
          <div class="url">${esc(t.url)}</div>
          ${t.path ? `<div class="url">保存位置：${esc(t.path)}</div>` : ''}
        </div>
        </div>
      </div>`;
    }).join('') + '</div>';

    page.forEach((t) => {
      const row = box.querySelector('[data-tid="' + t.id + '"]');
      if (!row) return;
      const field = (k) => row.querySelector('[data-f="' + k + '"]');
      taskEls.set(t.id, {
        row,
        bar: row.querySelector('[data-bar]'),
        pct: field('pct'), size: field('size'), speed: field('speed'),
        left: field('left'), segs: field('segs'), note: field('note'),
      });
    });
  }

  let pollTimer = null;
  function schedulePoll(anyRunning) {
    clearTimeout(pollTimer);
    const base = anyRunning ? 1000 : 8000;
    // 页面在后台时降频，别为了看不见的进度每秒刷一次
    pollTimer = setTimeout(pollTasks, document.hidden ? Math.max(base, 4000) : base);
  }

  // 继续：在原任务上接着下，不新建任务
  async function retryTask(id) {
    const d = await postJSON('/api/tasks/' + encodeURIComponent(id) + '/resume', {
      cookie: $('cookie').value.trim(), userAgent: $('ua').value.trim(),
    });
    if (d && d.ok) { toast('已继续，已下好的分片会跳过'); pollTasks(); }
    else { toast((d && d.error) || '继续失败', true); }
  }

  // ---------- 文件 ----------
  const playable = (n) => /\.(mp4|webm|m4v|mov)$/i.test(n);

  async function loadFiles() {
    const d = await api('/api/files');
    if (!d || !d.ok) return;
    state.files = d.files || [];
    $('statFileCount').textContent = state.files.length;
    $('statFileSize').textContent = state.files.length ? fmtSize(state.files.reduce((sum, f) => sum + (f.size || 0), 0)) : '0 B';
    $('statFilePlayable').textContent = state.files.filter((f) => playable(f.name)).length;
    const box = $('files');
    if (!state.files.length) { box.innerHTML = '<div class="empty"><b>媒体库还是空的</b><span>下载完成的视频会出现在这里</span></div>'; return; }
    box.innerHTML = '<table><thead><tr><th>文件</th><th>大小</th><th class="hide-sm">时间</th><th>操作</th></tr></thead><tbody>' +
      state.files.map((f) => {
        const when = new Date(f.mtime * 1000).toLocaleString('zh-CN', { hour12: false });
        const ops = [];
        if (!f.part) {
          ops.push(`<a class="link" href="/files/${encodeURIComponent(f.name)}">下载到本地</a>`);
          if (playable(f.name)) ops.push(`<button class="link" data-play="${esc(f.name)}">播放</button>`);
          ops.push(`<button class="link" data-audio="${esc(f.name)}">提取音频</button>`);
          if (/\.ts$/i.test(f.name)) ops.push(`<button class="link" data-convert="${esc(f.name)}">转 MP4</button>`);
        }
        ops.push(`<button class="link danger" data-rmfile="${esc(f.name)}">删除</button>`);
        return `<tr>
          <td>${esc(f.name)}${f.part ? ' <span class="kind">未完成</span>' : ''}</td>
          <td class="num">${fmtSize(f.size)}</td>
          <td class="num hide-sm">${esc(when)}</td>
          <td><div class="ops">${ops.join('')}</div></td></tr>`;
      }).join('') + '</tbody></table>';
  }

  // ---------- 请求头规则 ----------
  async function loadRules() {
    const d = await api('/api/header-rules');
    const box = $('ruleList');
    if (!d || !d.ok) { box.innerHTML = '<div class="empty">读取失败</div>'; return; }
    state.rules = d.rules || [];
    if (!state.rules.length) { box.innerHTML = '<div class="empty">还没有保存的规则</div>'; return; }
    box.innerHTML = '<table><thead><tr><th>域名</th><th>请求头</th><th style="width:120px">操作</th></tr></thead><tbody>' +
      state.rules.map((r) => `<tr>
        <td style="white-space:nowrap">${esc(r.host)}</td>
        <td><pre class="log" style="margin:0;max-height:120px">${esc(r.headers)}</pre></td>
        <td><button class="link" data-rule-edit="${esc(r.host)}">编辑</button><button class="link danger" data-rule-del="${esc(r.host)}">删除</button></td>
      </tr>`).join('') + '</tbody></table>';
  }

  async function saveRule() {
    const host = $('ruleHostM').value.trim();
    const headers = $('ruleHeadersM').value.trim();
    if (!host) { toast('先填域名', true); return; }
    const d = await api('/api/header-rules', {
      method: 'PUT', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ host, headers }),
    });
    if (d && d.ok) {
      toast(headers ? `已保存 ${d.host}（${d.count} 行）` : '已清空该域名');
      closeModal('ruleModal');
      loadRules();
    } else { toast((d && d.error) || '保存失败', true); }
  }

  function openRuleModal(host, headers) {
    $('ruleHostM').value = host || '';
    $('ruleHeadersM').value = headers || '';
    $('ruleModalTitle').textContent = host ? '修改 ' + host : '新增请求头规则';
    openModal('ruleModal');
    setTimeout(() => (host ? $('ruleHeadersM') : $('ruleHostM')).focus(), 30);
  }

  // ---------- 设置 ----------
  async function loadSettings() {
    const d = await api('/api/settings');
    if (d && d.ok && d.settings) {
      const s = d.settings;
      $('sConcurrency').value = s.concurrency || 8;
      $('sUserAgent').value = s.userAgent || '';
      $('sCookie').value = s.defaultCookie || '';
      $('sSubdir').value = s.saveSubdir || '';
      $('sAutoRemux').checked = !!s.autoRemux;
      $('sDeleteSegments').checked = s.deleteSegments !== false;
      $('sAutoRemux').disabled = !d.ffmpeg;
    }
  }

  async function saveSettings() {
    const body = {
      concurrency: parseInt($('sConcurrency').value, 10) || 8,
      userAgent: $('sUserAgent').value.trim(),
      defaultCookie: $('sCookie').value.trim(),
      saveSubdir: $('sSubdir').value.trim(),
      autoRemux: $('sAutoRemux').checked,
      deleteSegments: $('sDeleteSegments').checked,
    };
    const d = await api('/api/settings', { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
    if (d && d.ok) { toast('设置已保存'); loadSettings(); } else { toast((d && d.error) || '保存失败', true); }
  }

  // ---------- 播放器 ----------
  const openModal = (id) => { $(id).hidden = false; };
  const closeModal = (id) => { $(id).hidden = true; };

  const closePlayer = () => {
    const v = $('video');
    v.pause();
    v.removeAttribute('src');
    v.load();
    $('player').hidden = true;
  };

  // ---------- 事件绑定 ----------
  $('mainTabs').addEventListener('click', (e) => {
    const btn = e.target.closest('[data-nav]');
    if (btn) switchTab(btn.dataset.nav);
  });
  $('btnTheme').addEventListener('click', () => {
    applyTheme(document.documentElement.dataset.theme !== 'dark');
  });

  // 粘贴后自动解析：只在「填满空框」或「整段替换」时触发，往已有内容后面补一行不会打断
  $('urls').addEventListener('paste', () => {
    const ta = $('urls');
    const replacesAll = !ta.value.trim() || (ta.selectionStart === 0 && ta.selectionEnd === ta.value.length);
    setTimeout(() => { if (replacesAll && !state.probing && parseInput().length) probeAll(''); }, 160);
  });
  $('urls').addEventListener('keydown', (e) => {
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); probeAll(''); }
  });

  $('btnProbe').addEventListener('click', () => probeAll(''));
  $('btnProbeYtdlp').addEventListener('click', () => probeAll('ytdlp'));
  $('btnClear').addEventListener('click', () => { $('urls').value = ''; state.results = []; renderResults(); $('probeHint').textContent = ''; });
  $('proxyMode').addEventListener('change', () => { $('proxyUrl').hidden = $('proxyMode').value !== 'custom'; });

  $('btnCheckBili').addEventListener('click', async () => {
    const box = $('biliCheck');
    box.textContent = '检测中…';
    const ck = $('cookie').value.trim();
    const d = await api('/api/bili/check' + (ck ? '?cookie=' + encodeURIComponent(ck) : ''));
    if (!d || !d.ok) { box.textContent = (d && d.error) || '检测失败'; return; }
    const r = d.result || {};
    box.textContent = r.isLogin ? `已登录：${r.uname || '(未知)'}${r.vip ? '（大会员）' : '（非大会员）'}`
      : `未登录：Cookie 无效或已过期（${r.message || ('code ' + r.code)}）`;
  });

  $('btnCurlOpen').addEventListener('click', () => {
    $('curlInput').value = '';
    $('curlOutput').value = '';
    $('curlHost').value = '';
    $('curlHint').textContent = '';
    $('curlResult').hidden = true;
    $('btnCurlSaveRule').disabled = true;
    openModal('curlModal');
    setTimeout(() => $('curlInput').focus(), 30);
  });

  $('btnCurlExtract').addEventListener('click', async () => {
    const text = $('curlInput').value.trim();
    if (!text) { toast('先把 cURL 粘进去', true); return; }
    const d = await postJSON('/api/parse-curl', { text });
    if (!d || !d.ok) { toast((d && d.error) || '提取失败', true); return; }
    $('curlOutput').value = d.headers;
    // 从 cURL 里的第一个网址猜域名
    const m = text.match(/https?:\/\/([^\/\s'"]+)/i);
    $('curlHost').value = m ? m[1].toLowerCase() : '';
    $('curlResult').hidden = false;
    $('btnCurlSaveRule').disabled = false;
    $('curlHint').textContent = `提取到 ${d.count} 个请求头`;
  });

  $('btnCurlFill').addEventListener('click', () => {
    const val = $('curlOutput').value.trim();
    if (!val) { toast('先点「提取」', true); return; }
    $('headers').value = val;
    closeModal('curlModal');
    switchTab('parse');
    document.querySelector('details.adv').open = true;
    toast('已填入解析页的附加请求头');
  });

  $('btnCurlSaveRule').addEventListener('click', async () => {
    const host = $('curlHost').value.trim();
    const headers = $('curlOutput').value.trim();
    if (!host) { toast('填一下域名', true); return; }
    if (!headers) { toast('没有可保存的请求头', true); return; }
    const d = await api('/api/header-rules', {
      method: 'PUT', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ host: host.replace(/^https?:\/\//, '').replace(/\/.*$/, ''), headers }),
    });
    if (d && d.ok) {
      toast(`已保存 ${d.host}（${d.count} 行）`);
      closeModal('curlModal');
      loadRules();
    } else { toast((d && d.error) || '保存失败', true); }
  });

  $('btnSelectAll').addEventListener('click', () => { document.querySelectorAll('[data-pick]').forEach((el) => { el.checked = true; }); updateBatchCount(); });
  $('btnUnselect').addEventListener('click', () => { document.querySelectorAll('[data-pick]').forEach((el) => { el.checked = false; }); updateBatchCount(); });
  $('btnBatchDownload').addEventListener('click', batchDownload);

  $('btnSaveSettings').addEventListener('click', saveSettings);
  $('btnAddRule').addEventListener('click', () => openRuleModal('', ''));
  $('btnRuleSave').addEventListener('click', saveRule);
  $('btnRefreshFiles').addEventListener('click', loadFiles);

  // 弹窗的关闭按钮与遮罩
  document.addEventListener('click', (e) => {
    const closer = e.target.closest('[data-close]');
    if (closer) closeModal(closer.dataset.close);
  });
  ['ruleModal', 'curlModal'].forEach((id) => {
    $(id).addEventListener('click', (e) => { if (e.target === $(id)) closeModal(id); });
  });

  $('btnTaskPrev').addEventListener('click', () => { if (state.taskPage > 1) { state.taskPage--; renderTasks(); } });
  $('btnTaskNext').addEventListener('click', () => {
    const p = Math.max(1, Math.ceil(filteredTasks().length / state.taskPageSize));
    if (state.taskPage < p) { state.taskPage++; renderTasks(); }
  });
  $('taskPageSize').addEventListener('change', () => { state.taskPageSize = parseInt($('taskPageSize').value, 10) || 20; state.taskPage = 1; renderTasks(); });
  $('btnTaskSelAll').addEventListener('click', () => {
    filteredTasks().slice((state.taskPage - 1) * state.taskPageSize, state.taskPage * state.taskPageSize).forEach((t) => state.taskSel.add(t.id));
    renderTasks();
  });
  $('btnTaskDelSel').addEventListener('click', async () => {
    if (!state.taskSel.size) { toast('没选任务', true); return; }
    for (const id of Array.from(state.taskSel)) { await api('/api/tasks/' + encodeURIComponent(id), { method: 'DELETE' }); }
    state.taskSel.clear(); toast('已删除'); pollTasks();
  });
  $('btnClearDone').addEventListener('click', async () => {
    const finished = state.tasks.filter((t) => !(t.state === 'running' || t.state === 'queued'));
    for (const t of finished) { await api('/api/tasks/' + encodeURIComponent(t.id), { method: 'DELETE' }); }
    toast('已清理 ' + finished.length + ' 条'); pollTasks();
  });

  $('btnClosePlayer').addEventListener('click', closePlayer);
  $('player').addEventListener('click', (e) => { if (e.target === $('player')) closePlayer(); });
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    if (!$('player').hidden) { closePlayer(); return; }
    ['ruleModal', 'curlModal'].forEach((id) => { if (!$(id).hidden) closeModal(id); });
  });

  document.addEventListener('change', (e) => {
    const t = e.target;
    if (!(t instanceof HTMLElement)) return;
    if (t.dataset.pick !== undefined) updateBatchCount();
    if (t.dataset.tsel !== undefined) { t.checked ? state.taskSel.add(t.dataset.tsel) : state.taskSel.delete(t.dataset.tsel); }
  });

  document.addEventListener('click', async (e) => {
    const t = e.target.closest('[data-dl],[data-copy],[data-pause],[data-cancel],[data-retry],[data-rmtask],[data-detail],[data-copyerr],[data-play],[data-audio],[data-convert],[data-rmfile],[data-rule-edit],[data-rule-del],[data-tab]');
    if (!t) return;

    if (t.dataset.tab) { state.tasksFilter = t.dataset.tab; state.taskPage = 1; renderTaskTabs(); renderTasks(); return; }

    if (t.dataset.dl !== undefined) {
      if (await downloadOne(t.dataset.dl)) { toast('已加入下载队列'); pollTasks(); }
      return;
    }
    if (t.dataset.copy !== undefined) {
      const found = getItem(t.dataset.copy);
      if (!found) return;
      if (await copyText(found.it.url)) toast('地址已复制');
      else window.prompt('浏览器不允许直接写剪贴板，请手动复制这段地址：', found.it.url);
      return;
    }
    if (t.dataset.pause) { const d = await api('/api/tasks/' + encodeURIComponent(t.dataset.pause) + '/pause', { method: 'POST' }); d && d.ok ? toast('已暂停') : toast((d && d.error) || '暂停失败', true); pollTasks(); return; }
    if (t.dataset.cancel) { await api('/api/tasks/' + encodeURIComponent(t.dataset.cancel) + '/cancel', { method: 'POST' }); pollTasks(); return; }
    if (t.dataset.retry) { await retryTask(t.dataset.retry); return; }
    if (t.dataset.rmtask) { await api('/api/tasks/' + encodeURIComponent(t.dataset.rmtask), { method: 'DELETE' }); pollTasks(); return; }
    if (t.dataset.detail) { const box = document.querySelector('[data-detailbox="' + t.dataset.detail + '"]'); if (box) box.hidden = !box.hidden; return; }
    if (t.dataset.copyerr) {
      const task = state.tasks.find((x) => x.id === t.dataset.copyerr);
      if (!task) return;
      const text = [task.name, task.url, task.err].filter(Boolean).join('\n');
      if (await copyText(text)) toast('报错已复制'); else window.prompt('请手动复制：', text);
      return;
    }
    if (t.dataset.ruleEdit) {
      const rule = state.rules.find((r) => r.host === t.dataset.ruleEdit);
      if (!rule) return;
      openRuleModal(rule.host, rule.headers);
      return;
    }
    if (t.dataset.ruleDel) {
      if (!confirm('删除 ' + t.dataset.ruleDel + ' 的请求头规则？')) return;
      const d = await api('/api/header-rules?host=' + encodeURIComponent(t.dataset.ruleDel), { method: 'DELETE' });
      if (d && d.ok) { toast('已删除'); loadRules(); } else { toast((d && d.error) || '删除失败', true); }
      return;
    }
    if (t.dataset.play) {
      $('playerName').textContent = t.dataset.play;
      $('video').src = '/files/' + encodeURIComponent(t.dataset.play);
      $('player').hidden = false;
      $('video').play().catch(() => {});
      return;
    }
    if (t.dataset.audio) {
      t.disabled = true; toast('提取音频中…');
      const d = await postJSON('/api/extract', { name: t.dataset.audio, format: 'm4a' });
      if (d && d.ok) { toast('已生成 ' + d.name); loadFiles(); } else { toast((d && d.error) || '提取失败', true); t.disabled = false; }
      return;
    }
    if (t.dataset.convert) {
      t.disabled = true; toast('转换中…');
      const d = await postJSON('/api/convert', { name: t.dataset.convert });
      if (d && d.ok) { toast('已生成 ' + d.name); loadFiles(); } else { toast((d && d.error) || '转换失败', true); t.disabled = false; }
      return;
    }
    if (t.dataset.rmfile) {
      if (!confirm('确定删除 ' + t.dataset.rmfile + '？')) return;
      const d = await api('/api/files?name=' + encodeURIComponent(t.dataset.rmfile), { method: 'DELETE' });
      if (d && d.ok) { toast('已删除'); loadFiles(); } else { toast((d && d.error) || '删除失败', true); }
      return;
    }
  });

  // ---------- 启动 ----------
  initTheme();
  const initialTab = new URLSearchParams(location.search).get('tab') || 'parse';
  switchTab(PAGE_META[initialTab] ? initialTab : 'parse');
  loadHealth();
  loadSettings();
  loadRules();
  loadFiles();
  pollTasks();
  setInterval(loadHealth, 60000);
  setInterval(loadFiles, 15000);
})();

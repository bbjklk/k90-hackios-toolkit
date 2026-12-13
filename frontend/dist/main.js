/* K90 HackiOS Toolkit — 前端主逻辑 */

const logEl = document.getElementById('log');
const askBar = document.getElementById('ask-bar');
const askPrompt = document.getElementById('ask-prompt');
const askInput = document.getElementById('ask-input');
const progressWrap = document.getElementById('progress-wrap');
const progressBar = document.getElementById('progress-bar');
const progressLabel = document.getElementById('progress-label');
const progressDetail = document.getElementById('progress-detail');
const statusDot = document.getElementById('status-dot');
const statusText = document.getElementById('status-text');
const btnFollow = document.getElementById('btn-follow');

let askSeq = -1;
let busy = false;
let followLog = true; // 是否跟随滚动（滚到顶部时暂停，方便往回翻）

// ---------- 外观（浅色默认 / 深色可切换） ----------
const rootEl = document.documentElement;
function currentTheme() {
  return rootEl.getAttribute('data-theme') === 'dark' ? 'dark' : 'light';
}

// ---------- 日志渲染 ----------
// 后端日志色（log.go 里的 Color* 常量）饱和度偏高，且是按深色背景配的。
// 这里做一层「显示色映射」：只改显示，不动后端语义；未知颜色原样透传。
const LOG_TONE = {
  dark: {
    '#E1E1E1': '#D3D6DB', // default
    '#FFFFFF': '#F1F2F4', // white
    '#969696': '#868B94', // dark gray
    '#78DC78': '#8FCF9B', // green
    '#F0C85A': '#D8BC78', // yellow
    '#F06E6E': '#E08B84', // red
    '#78C8F0': '#8FBEDB', // cyan
    '#FF7A29': '#DDA273', // accent
    '#3884FF': '#7FA9E8'  // primary
  },
  light: {
    '#E1E1E1': '#3A3C40',
    '#FFFFFF': '#1D1D1F',
    '#969696': '#868B94',
    '#78DC78': '#3F9A62',
    '#F0C85A': '#A8842A',
    '#F06E6E': '#C8504A',
    '#78C8F0': '#2F7FA8',
    '#FF7A29': '#C2702F',
    '#3884FF': '#2F6FD0'
  }
};
function tone(color) {
  if (!color) return '';
  return LOG_TONE[currentTheme()][color.toUpperCase()] || color;
}

const searchLog = document.getElementById('log-search');
const levelLog = document.getElementById('log-level');
const copyLog = document.getElementById('log-copy');
const logCount = document.getElementById('log-count');
let visibleLogs = 0, copyTimer, clearedHistory = false;
const clock = new Intl.DateTimeFormat('zh-CN', {timeStyle:'medium', hour12:false});
function matchLog(row) {
  row.hidden = !!(levelLog.value && levelLog.value !== row.dataset.level) ||
    !row.dataset.raw.toLowerCase().includes(searchLog.value.trim().toLowerCase());
  if (!row.hidden) visibleLogs++;
}
function updateLogs() {
  const total = logEl.childElementCount;
  logCount.textContent = `${visibleLogs} / ${total}`;
  copyLog.disabled = !visibleLogs;
  if (visibleLogs) delete logEl.dataset.empty;
  else logEl.dataset.empty = total ? '没有匹配的日志' : '暂无日志 · 任务开始后将在这里显示';
  if (followLog) logEl.scrollTop = logEl.scrollHeight;
}
function filterLogs() {
  visibleLogs = 0;
  logEl.querySelectorAll('.log-row').forEach(matchLog);
  updateLogs();
}
searchLog.addEventListener('input', filterLogs);
levelLog.addEventListener('change', filterLogs);
copyLog.addEventListener('click', async () => {
  const text = Array.from(logEl.querySelectorAll('.log-row:not([hidden])'), r => r.dataset.raw).join('\n');
  try {
    if (navigator.clipboard?.writeText) await navigator.clipboard.writeText(text);
    else if (window.runtime?.ClipboardSetText) {
      if (await window.runtime.ClipboardSetText(text) === false) throw Error();
    } else throw Error();
    copyLog.textContent = '已复制';
  } catch { copyLog.textContent = '复制失败'; }
  clearTimeout(copyTimer);
  copyTimer = setTimeout(() => { copyLog.textContent = '复制结果'; }, 1600);
});
function makeLogRow(entry, history) {
  const raw = String(entry.text ?? '');
  const prefix = raw.match(/^\s*(\[OK\]|\[!!\]|\[XX\]|>>)\s*/);
  const level = ({'[OK]':'OK','[!!]':'WARN','[XX]':'ERROR','>>':'STEP'})[prefix?.[1]] ||
    (entry.color?.toUpperCase() === '#F06E6E' ? 'ERROR' : 'INFO');
  const row = document.createElement('div');
  row.className = 'log-row';
  Object.assign(row.dataset, { raw, level, color:entry.color || '' });
  row.style.color = tone(entry.color);
  const stamp = document.createElement('time'), tag = document.createElement('b'), msg = document.createElement('span');
  stamp.textContent = history ? '历史' : clock.format(new Date());
  tag.textContent = level;
  msg.textContent = raw.slice(prefix?.[0].length || 0);
  row.append(stamp, tag, msg);
  matchLog(row);
  return row;
}
function trimLogs() {
  while (logEl.childElementCount > 3000) {
    if (!logEl.firstElementChild.hidden) visibleLogs--;
    logEl.firstElementChild.remove();
  }
  updateLogs();
}
function appendLog(entry) {
  logEl.appendChild(makeLogRow(entry, false));
  trimLogs();
}

const pollErrors = new Map();
async function callBackend(name, ...args) {
  try {
    if (typeof App.raw?.[name] !== 'function') throw new Error('API unavailable');
    const result = await App.call(name, ...args);
    pollErrors.delete(name);
    return result;
  } catch (err) {
    const polling = name === 'GetDeviceInfo' || name === 'GateActive' || name === 'IsBusy';
    const now = Date.now();
    if (!polling || !pollErrors.has(name) || now - pollErrors.get(name) >= 30000) {
      if (polling) pollErrors.set(name, now);
      console.error('[backend]', name, err);
      const msg = document.documentElement.lang === 'en' ? 'Backend call failed' : '后端调用失败';
      appendLog({ text: `${msg}: ${name} — ${String(err?.message || err).slice(0, 300)}`, color: '#F06E6E' });
    }
    if (name.startsWith('Run')) throw err;
    return null;
  }
}

App.on('log', appendLog);
App.on('log-clear', () => {
  clearedHistory = true;
  logEl.replaceChildren();
  searchLog.value = levelLog.value = '';
  followLog = true;
  btnFollow.classList.remove('show');
  filterLogs();
});

// 用户手动往上翻时暂停跟随，滚回底部自动恢复
logEl.addEventListener('scroll', () => {
  const atBottom = logEl.scrollHeight - logEl.scrollTop - logEl.clientHeight < 24;
  followLog = atBottom;
  btnFollow.classList.toggle('show', !followLog);
}, { passive: true });

btnFollow.addEventListener('click', () => {
  followLog = true;
  logEl.scrollTop = logEl.scrollHeight;
  btnFollow.classList.remove('show');
});

// ---------- 进度 ----------
App.on('progress', (p) => {
  progressWrap.classList.add('show');
  progressLabel.textContent = p.label || '';
  progressDetail.textContent = p.detail || '';
  if (p.pct >= 0) {
    progressBar.classList.remove('marquee');
    progressBar.style.width = p.pct + '%';
  } else {
    progressBar.classList.add('marquee');
  }
});

// ---------- 任务状态 ----------
let pendingRun = null;
const lastClick = new Map();

// 仅在派发成功却缺少启动事件时重查，不重发任务。
async function checkPendingRun() {
  const request = pendingRun;
  if (!request?.dispatched || request.checking) return;
  request.checking = true;
  try {
    const active = await callBackend('IsBusy');
    if (pendingRun === request && active === false) {
      pendingRun = null;
      setButtonsEnabled(true);
    }
  } finally {
    request.checking = false;
  }
}
setInterval(checkPendingRun, 2000);
const REPEAT_GUARD_MS = 400;

async function requestRun(action) {
  if (busy || pendingRun) return;
  const now = performance.now();
  // 短任务可能在双击的第二下之前就已结束。
  if (now - (lastClick.get(action) ?? -Infinity) < REPEAT_GUARD_MS) return;
  lastClick.set(action, now);
  const request = { dispatched: false, checking: false };
  pendingRun = request;
  setButtonsEnabled(false);
  try {
    await callBackend(action);
  } catch {
    if (pendingRun !== request) return;
    pendingRun = null;
    setButtonsEnabled(true);
    return;
  }
  if (pendingRun !== request) return;
  request.dispatched = true;
  await checkPendingRun();
}

App.on('task:start', (d) => {
  pendingRun = null;
  busy = true;
  setButtonsEnabled(false);
  statusDot.classList.remove('err');
  statusDot.classList.add('busy');
  statusText.textContent = '执行中：' + (d && d.label ? d.label : '');
});
// 任务结束后后端要求立刻刷新设备状态（写操作改过槽位/分区）
App.on('device-refresh', () => pollDevice());

App.on('task:done', (d) => {
  pendingRun = null;
  busy = false;
  setButtonsEnabled(true);
  statusDot.classList.remove('busy');
  const ok = !!(d && d.ok);
  statusDot.classList.toggle('err', !ok);
  statusText.textContent = ok ? '就绪' : '出错（见日志）';
  progressWrap.classList.remove('show');
  progressBar.classList.remove('marquee');
});

function setButtonsEnabled(enabled) {
  document.querySelectorAll('.btn').forEach(b => {
    if (b.dataset.action && b.dataset.action.startsWith('Run')) b.disabled = !enabled;
  });
}

// ---------- 确认闸门 ----------
// 事件可能发在前端还没 ready（或页面刷新）时，先缓存起来，ready 后再补显示。
let pendingAsk = null;
App.on('ask', (d) => {
  askSeq = d && d.seq != null ? d.seq : -1;
  askPrompt.textContent = d && d.prompt ? d.prompt : '请输入：';
  askBar.classList.add('show');
  askInput.value = '';
  askInput.focus();
  pendingAsk = null;
});
App.on('ask:clear', () => {
  askBar.classList.remove('show');
  askSeq = -1;
  pendingAsk = null;
});

// 启动后主动问一次后端：万一 ask 事件错过，这里能把输入条补回来
function syncGate() {
  callBackend('GateActive').then(active => {
    if (active == null) return;
    if (active && !askBar.classList.contains('show')) {
      askBar.classList.add('show');
      if (!askPrompt.textContent) askPrompt.textContent = '请输入：';
      askInput.focus();
    } else if (!active && askBar.classList.contains('show')) {
      askBar.classList.remove('show');
    }
  });
}

function submitAsk() {
  const v = askInput.value;
  callBackend('SubmitInput', v);
}
askInput.addEventListener('keydown', (e) => {
  if (e.key === 'Enter') { e.preventDefault(); submitAsk(); }
});
document.getElementById('ask-submit').addEventListener('click', submitAsk);
document.getElementById('ask-abort').addEventListener('click', () => {
  callBackend('AbortTask');
});

// ---------- 按钮绑定 ----------
document.querySelectorAll('.btn[data-action]').forEach(btn => {
  btn.addEventListener('click', () => {
    const action = btn.dataset.action;
    if (action.startsWith('Run')) {
      requestRun(action);
    } else if (action === 'openWorkDir') {
      callBackend('GetWorkDir').then(p => { if (p) callBackend('OpenPath', p); });
    } else if (action === 'openRepo') {
      callBackend('OpenPath', 'https://github.com/iola1999/hackios-redmi-k90-annibale');
    }
  });
});

document.getElementById('btn-clear').addEventListener('click', () => callBackend('ClearLog'));
document.getElementById('btn-refresh').addEventListener('click', pollDevice);

// ---------- 窗口控制（无边框窗口的红绿灯） ----------
// 只有「Wails 运行时可用 + 后端报告窗口是无边框」时才显示并接线；
// 浏览器里直接打开静态页、或改回原生标题栏时保持隐藏，避免出现死按钮。
const winRt = window.runtime || null;
function enableWindowControls() {
  const lightsEl = document.getElementById('lights');
  if (!lightsEl || !winRt || typeof winRt.Quit !== 'function') return;
  lightsEl.classList.add('on');
  const toggleMax = () => {
    if (typeof winRt.WindowIsMaximised === 'function' && winRt.WindowIsMaximised()) {
      winRt.WindowUnmaximise();
    } else if (typeof winRt.WindowMaximise === 'function') {
      winRt.WindowMaximise();
    }
  };
  document.getElementById('win-close').addEventListener('click', () => winRt.Quit());
  document.getElementById('win-min').addEventListener('click', () => {
    if (typeof winRt.WindowMinimise === 'function') winRt.WindowMinimise();
  });
  document.getElementById('win-max').addEventListener('click', toggleMax);
  // 双击标题栏空白处 = 最大化 / 还原（macOS 习惯）
  document.getElementById('titlebar').addEventListener('dblclick', (e) => {
    if (e.target.closest('button')) return;
    toggleMax();
  });
}

// ---------- 外观切换 ----------
function applyTheme(theme) {
  if (theme !== 'dark' && theme !== 'light') return;
  rootEl.setAttribute('data-theme', theme);
  try { localStorage.setItem('k90-theme', theme); } catch (e) { /* 隐私模式下忽略 */ }
  document.querySelectorAll('.ts-btn').forEach(b => {
    b.classList.toggle('on', b.dataset.theme === theme);
    b.setAttribute('aria-pressed', b.dataset.theme === theme ? 'true' : 'false');
  });
  // 已渲染的日志行按新外观重新着色
  logEl.querySelectorAll('.log-row').forEach(r => {
    const c = tone(r.dataset.color);
    r.style.color = c || '';
  });
}
document.querySelectorAll('.ts-btn').forEach(b => {
  b.addEventListener('click', () => applyTheme(b.dataset.theme));
});
// 同步按钮状态（首帧前 head 里的脚本已按 localStorage 设好 data-theme）
document.querySelectorAll('.ts-btn').forEach(b => {
  b.classList.toggle('on', b.dataset.theme === currentTheme());
  b.setAttribute('aria-pressed', b.dataset.theme === currentTheme() ? 'true' : 'false');
});

// ---------- 设备状态轮询 ----------
let deviceSnapshot, deviceSeq = 0;
function renderDevice(info) {
  const en = document.documentElement.lang === 'en';
  const state = info.state || 'offline';
  const el = key => document.getElementById('dev-' + key);
  const details = ['ok','fastboot','recovery'].includes(state);
  const badge = el('state');
  badge.textContent = tState(state, state);
  badge.className = state === 'ok' ? 'ok' : ['error','no-adb'].includes(state) ? 'err' : state === 'offline' ? '' : 'warn';
  el('model').textContent = details ? info.model || '' : '';
  document.querySelector('.devfields').hidden = !details;
  el('os').textContent = info.os || '—';
  el('slot').textContent = String(info.slot || '—').replace(/^_/, '').toUpperCase();
  el('vb').textContent = info.vb || '—';
  el('root').textContent = info.root === 'yes' ? (en ? 'Available' : '已获取') : info.root ? (en ? 'Unavailable' : '不可用') : '—';
  const n = parseInt(info.batt, 10);
  const battery = el('batt');
  battery.textContent = details && n >= 0 && n <= 100 ? n + '%' : '';
  battery.style.setProperty('--level', battery.textContent || '0%');
  battery.classList.toggle('warn', n < 25);
  const foot = document.getElementById('devfoot');
  const hints = en ? {offline:'Connect a device via USB.', unauthorized:'Allow USB debugging on the phone.', multi:'Connect only one device.',error:'Unable to read device information. Retrying…','no-adb':'ADB unavailable.'} : {offline:'请通过 USB 连接设备',unauthorized:'请在手机上允许 USB 调试',multi:'请只连接一台设备',error:'暂时无法读取设备信息，正在重试…','no-adb':'ADB 不可用，请检查运行环境'};
  foot.classList.toggle('warn', !!info.other || !!hints[state] && state !== 'offline');
  foot.textContent = info.other ? (en ? 'Not annibale: ' : '设备不是 annibale：') + info.other : hints[state] || (state === 'ok' ? [info.sn, (en ? 'Updated ' : '刷新于 ') + info.updated].filter(Boolean).join(' · ') : '');
}
async function pollDevice() {
  const seq = ++deviceSeq;
  const info = await callBackend('GetDeviceInfo');
  if (seq !== deviceSeq) return;
  deviceSnapshot = { ...(info || {state:'error'}), updated:new Date().toLocaleTimeString('zh-CN',{hour12:false}) };
  renderDevice(deviceSnapshot);
}
new MutationObserver(() => { if (deviceSnapshot) renderDevice(deviceSnapshot); })
  .observe(document.documentElement, {attributes:true, attributeFilter:['lang']});

// ---------- 初始信息 ----------
callBackend('GetInfo').then(info => {
  if (!info) return;
  document.getElementById('version').textContent = 'REDMI K90 · annibale · ' + (info.version || '');
  document.getElementById('workdir').textContent = info.workdir || '';
  document.getElementById('build').textContent = (info.version || '').split('+')[1] || '';
  if (info.frameless) enableWindowControls();
});

// 加载历史日志
callBackend('GetHistory').then(hist => {
  if (!Array.isArray(hist) || clearedHistory) return;
  const fragment = document.createDocumentFragment();
  hist.slice(-3000).forEach(entry => fragment.appendChild(makeLogRow(entry, true)));
  logEl.prepend(fragment);
  trimLogs();
});

pollDevice();
setInterval(pollDevice, 3000);
setInterval(syncGate, 2000);

// 界面双语：首帧应用上次选择并绑定切换按钮
if (typeof initLangSwitch === 'function') initLangSwitch();

// 启动时查一次部署断点：有断点就给「续接」按钮加个高亮点，让人知道能接着跑
(function initResumeBadge() {
  if (!App || typeof App.call !== 'function') return;
  callBackend('GetPendingDeploy').then((info) => {
    const btn = document.getElementById('btn-resume');
    if (!btn || !info || !info.exists) return;
    btn.classList.add('has-pending');
    btn.title = '上次部署停在「' + (info.lastDone || '未知') + '」，已完成 ' + info.doneCount + ' 步';
  });
})();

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

function appendLog(entry) {
  const div = document.createElement('div');
  div.className = 'log-row';
  div.textContent = entry.text != null ? entry.text : '';
  // 记住后端原始色，切换外观时好重新着色
  div.dataset.color = entry.color || '';
  const c = tone(entry.color);
  if (c) div.style.color = c;
  logEl.appendChild(div);
  // 前端也要做上限：后端只管历史数组，DOM 无限追加会把内存吃上去
  while (logEl.childElementCount > 3000) {
    logEl.removeChild(logEl.firstElementChild);
  }
  if (followLog) logEl.scrollTop = logEl.scrollHeight;
}

App.on('log', appendLog);
App.on('log-clear', () => { logEl.innerHTML = ''; });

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
App.on('task:start', (d) => {
  busy = true;
  setButtonsEnabled(false);
  statusDot.classList.remove('err');
  statusDot.classList.add('busy');
  statusText.textContent = '执行中：' + (d && d.label ? d.label : '');
});
// 任务结束后后端要求立刻刷新设备状态（写操作改过槽位/分区）
App.on('device-refresh', () => pollDevice());

App.on('task:done', (d) => {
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
  App.call('GateActive').then(active => {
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
  App.call('SubmitInput', v);
}
askInput.addEventListener('keydown', (e) => {
  if (e.key === 'Enter') { e.preventDefault(); submitAsk(); }
});
document.getElementById('ask-submit').addEventListener('click', submitAsk);
document.getElementById('ask-abort').addEventListener('click', () => {
  App.call('AbortTask');
});

// ---------- 按钮绑定 ----------
document.querySelectorAll('.btn[data-action]').forEach(btn => {
  btn.addEventListener('click', () => {
    const action = btn.dataset.action;
    if (action.startsWith('Run')) {
      if (busy) return;
      App.call(action);
    } else if (action === 'openWorkDir') {
      App.call('GetWorkDir').then(p => { if (p) App.call('OpenPath', p); });
    } else if (action === 'openRepo') {
      App.call('OpenPath', 'https://github.com/iola1999/hackios-redmi-k90-annibale');
    }
  });
});

document.getElementById('btn-clear').addEventListener('click', () => App.call('ClearLog'));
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
const devMap = {
  state: 'dev-state', model: 'dev-model', os: 'dev-os', slot: 'dev-slot',
  root: 'dev-root', vb: 'dev-vb', batt: 'dev-batt'
};
// 状态文字走 i18n.js 的 tState，切换语言后不会被轮询覆盖回中文
  const stateText = { get: (k) => (typeof tState === 'function' ? tState(k, k) : k) };
function cls(el, key, val) {
  el.className = '';
  if (key === 'state') {
    if (val === 'ok') el.className = 'ok';
    else if (val === 'fastboot' || val === 'recovery') el.className = 'warn';
    else if (val === 'no-adb' || val === 'error') el.className = 'err';
  } else if (key === 'root') {
    el.className = val === 'yes' ? 'ok' : 'warn';
  } else if (key === 'vb') {
    if (val === 'orange') el.className = 'ok';
    else if (val && val !== '?') el.className = 'warn';
  } else if (key === 'batt') {
    const n = parseInt(val, 10);
    if (!isNaN(n)) el.className = n < 25 ? 'warn' : '';
  }
}
function pollDevice() {
  App.call('GetDeviceInfo').then(info => {
    if (!info) return;
    for (const [k, id] of Object.entries(devMap)) {
      const el = document.getElementById(id);
      if (!el) continue;
      let v = info[k];
      if (k === 'state') v = stateText.get(v) || v || (typeof tState === 'function' ? tState('offline') : '离线');
      if (k === 'root') v = v === 'yes' ? '已获取' : (v ? '拿不到' : '-');
      if (k === 'slot' && v) v = v.replace('_', '');
      el.textContent = v || '-';
      cls(el, k, info[k]);
    }
    const foot = document.getElementById('devfoot');
    foot.classList.remove('warn');
    if (info.other) {
      foot.textContent = '  注意：这台不是 annibale（' + info.other + '）';
      foot.classList.add('warn');
    } else if (info.state === 'unauthorized') {
      foot.textContent = '  手机上点「允许 USB 调试」，勾选一律允许';
      foot.classList.add('warn');
    } else if (info.state === 'ok' && info.sn) {
      foot.textContent = '  ' + info.sn + ' · 刷新于 ' + new Date().toLocaleTimeString('zh-CN', { hour12: false });
    }
  });
}

// ---------- 初始信息 ----------
App.call('GetInfo').then(info => {
  if (!info) return;
  document.getElementById('version').textContent = 'REDMI K90 · annibale · ' + (info.version || '');
  document.getElementById('workdir').textContent = info.workdir || '';
  document.getElementById('build').textContent = (info.version || '').split('+')[1] || '';
  if (info.frameless) enableWindowControls();
});

// 加载历史日志
App.call('GetHistory').then(hist => {
  if (Array.isArray(hist)) hist.forEach(appendLog);
});

pollDevice();
setInterval(pollDevice, 3000);
setInterval(syncGate, 2000);

// 界面双语：首帧应用上次选择并绑定切换按钮
if (typeof initLangSwitch === 'function') initLangSwitch();

// 启动时查一次部署断点：有断点就给「续接」按钮加个高亮点，让人知道能接着跑
(function initResumeBadge() {
  if (!App || typeof App.call !== 'function') return;
  App.call('GetPendingDeploy').then((info) => {
    const btn = document.getElementById('btn-resume');
    if (!btn || !info || !info.exists) return;
    btn.classList.add('has-pending');
    btn.title = '上次部署停在「' + (info.lastDone || '未知') + '」，已完成 ' + info.doneCount + ' 步';
  }).catch(() => {});
})();

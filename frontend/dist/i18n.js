/* 界面双语词表与切换逻辑。
   只覆盖静态界面文案。后端日志仍是中文——日志里大量是 adb / fastboot 的原始输出，
   本来就中英混排，翻译收益低。 */

const I18N = {
  zh: {
    'win.close': '关闭',
    'win.min': '最小化',
    'win.max': '最大化 / 还原',
    'theme.light': '浅色外观',
    'theme.dark': '深色外观',
    'btn.refresh': '刷新设备状态',

    'sec.flash': '刷机与恢复',
    'sec.diag': '环境与只读诊断',
    'sec.clean': '清理（会删文件）',
    'sec.help': '说明与入口',

    'btn.install': '完整部署 iOS',
    'btn.resume': '续接当前部署',
    'btn.fastflash': '重刷 boot（快速通道）',
    'btn.backtoandroid': '一键回安卓（切 a 槽）',
    'btn.restore': '恢复安卓（原厂 GPT）',
    'btn.envfix': '一键部署环境（自动补齐）',
    'btn.triage': '状态分诊（卡住先点这个）',
    'btn.envcheck': '环境检查',
    'btn.migrate': '升级数据盘检查',
    'btn.health': '设备体检',
    'btn.firmware': '固件比对',
    'btn.fwexport': '固件比对并导出',
    'btn.fwbaseline': '保存固件基线',
    'btn.diag': '导出诊断包',
    'btn.clearpreview': '清理预览',
    'btn.clear': '清理缓存与残留',
    'btn.bootinfo': '开机 / 切换说明',
    'btn.disclaimer': '免责声明与开源致谢',
    'btn.opendir': '打开工作目录',
    'btn.repo': '上游仓库与作者',

    'status.ready': '就绪',
    'main.log': '执行日志',
    'btn.follow': '回到最新',
    'btn.clearLog': '清空',
    'ask.submit': '回车确认',
    'ask.abort': '中止',

    'dev.conn': '连接',
    'dev.model': '型号',
    'dev.os': '系统',
    'dev.slot': '槽位',
    'dev.root': 'Root',
    'dev.vb': '引导',
    'dev.batt': '电量',
    'dev.offline': '离线',
    'devfoot': '连接状态每 3 秒自动刷新',
  },

  en: {
    'win.close': 'Close',
    'win.min': 'Minimize',
    'win.max': 'Maximize / Restore',
    'theme.light': 'Light theme',
    'theme.dark': 'Dark theme',
    'btn.refresh': 'Refresh device',

    'sec.flash': 'Flashing & Recovery',
    'sec.diag': 'Environment & Diagnostics',
    'sec.clean': 'Cleanup (deletes files)',
    'sec.help': 'Docs & Links',

    'btn.install': 'Full iOS Deployment',
    'btn.resume': 'Resume Deployment',
    'btn.fastflash': 'Reflash boot (fast path)',
    'btn.backtoandroid': 'Back to Android (slot a)',
    'btn.restore': 'Restore Android (stock GPT)',
    'btn.envfix': 'Set Up Environment',
    'btn.triage': 'Triage (start here if stuck)',
    'btn.envcheck': 'Check Environment',
    'btn.migrate': 'Data Volume Check',
    'btn.health': 'Device Health',
    'btn.firmware': 'Compare Firmware',
    'btn.fwexport': 'Compare & Export',
    'btn.fwbaseline': 'Save Firmware Baseline',
    'btn.diag': 'Export Diagnostics',
    'btn.clearpreview': 'Preview Cleanup',
    'btn.clear': 'Clean Cache & Leftovers',
    'btn.bootinfo': 'Boot & Switch Guide',
    'btn.disclaimer': 'Disclaimer & Credits',
    'btn.opendir': 'Open Work Directory',
    'btn.repo': 'Upstream Repository',

    'status.ready': 'Ready',
    'main.log': 'Execution Log',
    'btn.follow': 'Jump to Latest',
    'btn.clearLog': 'Clear',
    'ask.submit': 'Submit',
    'ask.abort': 'Abort',

    'dev.conn': 'Connection',
    'dev.model': 'Model',
    'dev.os': 'System',
    'dev.slot': 'Slot',
    'dev.root': 'Root',
    'dev.vb': 'Verified Boot',
    'dev.batt': 'Battery',
    'dev.offline': 'Offline',
    'devfoot': 'Status refreshes every 3 seconds',
  },
};

function currentLang() {
  const l = document.documentElement.getAttribute('lang') || '';
  return l.toLowerCase().startsWith('en') ? 'en' : 'zh';
}

// 把整页静态文案换到指定语言
function applyLang(lang) {
  if (lang !== 'zh' && lang !== 'en') return;
  const dict = I18N[lang];

  document.querySelectorAll('[data-i18n]').forEach((el) => {
    const k = el.dataset.i18n;
    if (dict[k]) el.textContent = dict[k];
  });

  document.querySelectorAll('[data-i18n-title]').forEach((el) => {
    const k = el.dataset.i18nTitle;
    if (!dict[k]) return;
    el.setAttribute('title', dict[k]);
    el.setAttribute('aria-label', dict[k]);
  });

  document.documentElement.setAttribute('lang', lang === 'zh' ? 'zh-CN' : 'en');
  try { localStorage.setItem('k90-lang', lang); } catch (e) { /* 隐私模式忽略 */ }

  document.querySelectorAll('#lang-switch .ts-btn').forEach((b) => {
    const on = b.dataset.lang === lang;
    b.classList.toggle('on', on);
    b.setAttribute('aria-pressed', on ? 'true' : 'false');
  });
}

// 绑定切换按钮（DOM 就绪后调用）
function initLangSwitch() {
  const lang = currentLang();
  applyLang(lang);
  document.querySelectorAll('#lang-switch .ts-btn').forEach((b) => {
    b.addEventListener('click', () => applyLang(b.dataset.lang));
  });
}

// 设备状态卡的文字（每 3 秒由 pollDevice 重写，必须走这里，否则会被中文覆盖）
const STATE_TEXT = {
  zh: {
    ok: '已连接', offline: '离线', unauthorized: '未授权', multi: '多台设备',
    fastboot: 'fastboot', recovery: 'recovery', 'no-adb': '缺 adb', error: '探测失败',
    busy: '任务执行中',
  },
  en: {
    ok: 'Connected', offline: 'Offline', unauthorized: 'Unauthorized', multi: 'Multiple devices',
    fastboot: 'fastboot', recovery: 'recovery', 'no-adb': 'adb missing', error: 'Probe failed',
    busy: 'Task running',
  },
};

function tState(key, fallback) {
  const d = STATE_TEXT[currentLang()];
  if (d && d[key]) return d[key];
  return fallback || key;
}

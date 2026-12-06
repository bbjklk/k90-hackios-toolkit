/* Wails 桥接层：把 window.go.<包名>.App.* 和 window.runtime.EventsOn 封装成易用的 API。
   Wails v2 运行时会注入 window.go 与 window.runtime（通过 go:embed + Bind 自动接线）。
   本项目 Go 包名是 backend，所以绑定在 window.go.backend.App；若尚未注入
   （例如在浏览器里调试静态页），提供 no-op 兜底，避免报错。 */

const App = (function () {
  function getApp() {
    // Wails v2 按 Go 包名注入绑定：本项目包名是 backend，实际路径是 window.go.backend.App。
    // 这里同时兼容 main 和直接挂在 window.go 上的写法，换包名时前端不用跟着改。
    const g = window.go;
    if (!g) return null;
    for (const c of [g.backend && g.backend.App, g.main && g.main.App, g.App]) {
      if (c && typeof c === 'object') return c;
    }
    return null;
  }
  function call(name, ...args) {
    const a = getApp();
    if (!a || typeof a[name] !== 'function') {
      console.warn('[bridge] App.' + name + ' 不可用');
      return Promise.resolve(null);
    }
    return a[name](...args);
  }
  function on(event, cb) {
    if (window.runtime && typeof window.runtime.EventsOn === 'function') {
      window.runtime.EventsOn(event, cb);
    } else {
      console.warn('[bridge] runtime.EventsOn 不可用，忽略事件 ' + event);
    }
  }
  return { call, on, get raw() { return getApp(); } };
})();

'use strict';
/* theme.js 首屏预热（主题 + 侧栏收起状态）：由 index.html 的 <head> 以同步脚本加载
 * （必须在 <style> 之后、body 解析之前），避免刷新时先按深色/展开的默认值画一帧
 * 再被 app.js 翻回用户偏好。
 *
 * 判定规则与 app.js 的 effTheme() 必须逐字一致：
 *   只有存了 light / dark 才按存的来，其余（auto、缺失、脏值）跟随系统。
 * CSP 是 script-src 'self'，所以不能写成内联脚本。
 */
(function () {
  var saved = 'auto';
  try {
    saved = localStorage.getItem('capy2api.theme') || 'auto';
  } catch (e) {
    /* 隐私模式或禁用存储：退回跟随系统 */
  }
  var eff = saved === 'auto'
    ? (window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark')
    : saved;
  document.documentElement.setAttribute('data-theme', eff);

  try {
    if (localStorage.getItem('capy2api.navCollapsed') === '1') {
      document.documentElement.classList.add('nav-collapsed');
    }
  } catch (e) {
    /* 读不到存储：默认展开 */
  }
})();

// Homewatch: свой JS только там, где без него нельзя.
// Без скрипта страницы работают: тема меняется обычной формой POST /prefs.
(function () {
  'use strict';
  var root = document.documentElement;

  // 1. Проверка ширины. Сервер угадал вариант по заголовкам (cookie hw_view ещё нет).
  //    Если догадка неверна, ставим cookie и один раз перезагружаем страницу.
  if (root.hasAttribute('data-view-guess')) {
    var want = window.matchMedia('(max-width: 767px)').matches ? 'mobile' : 'desktop';
    if (want !== root.dataset.view) {
      document.cookie = 'hw_view=' + want + '; path=/; max-age=31536000; samesite=lax';
      if (!sessionStorage.getItem('hw_view_reloaded')) {
        sessionStorage.setItem('hw_view_reloaded', '1');
        location.reload();
        return;
      }
    }
  }

  // 2. Тема: меняем атрибут сразу и сохраняем выбор без перезагрузки.
  function systemTheme() {
    return window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark';
  }

  function syncToggles(theme) {
    document.querySelectorAll('[data-theme-form] .theme-btn').forEach(function (b) {
      b.setAttribute('aria-pressed', String(b.value === theme));
    });
    var effective = theme === 'auto' ? systemTheme() : theme;
    document.querySelectorAll('[data-toggle-theme]').forEach(function (b) {
      b.value = effective === 'light' ? 'dark' : 'light';
      b.textContent = effective === 'light' ? 'Тёмная' : 'Светлая';
    });
  }

  document.addEventListener('submit', function (e) {
    var form = e.target.closest('[data-theme-form]');
    if (!form || !e.submitter || !e.submitter.value) return;
    e.preventDefault();
    var theme = e.submitter.value;
    root.dataset.theme = theme;
    syncToggles(theme);
    fetch('/prefs', {
      method: 'POST',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded', 'X-HW-Fetch': '1' },
      body: 'theme=' + encodeURIComponent(theme),
      credentials: 'same-origin'
    });
  });

  // Подпись кнопки на телефоне при теме «как в системе» знает только браузер.
  syncToggles(root.dataset.theme);
  // После перехода через htmx меню и кнопки приходят заново.
  document.addEventListener('htmx:afterSettle', function () { syncToggles(root.dataset.theme); });
})();

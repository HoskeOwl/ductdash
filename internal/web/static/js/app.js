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

  // 3. Окна: подтверждение удаления и «Найти chatId». Без скрипта те же блоки открываются страницами.
  //    Окно каждый раз ищем заново: при возврате «Назад» htmx заменяет всё содержимое body,
  //    и ссылка на прежний элемент вела бы в никуда.
  function getDialog() { return document.getElementById('dialog'); }

  document.addEventListener('htmx:afterSwap', function (e) {
    var t = e.detail.target;
    var dialog = getDialog();
    if (!dialog || !t) return;
    if (t === dialog) {
      if (dialog.childElementCount && !dialog.open) dialog.showModal();
    } else if (t.id === 'content' && dialog.open) {
      dialog.close();
    }
  });
  // В сохранённой странице окно могло остаться открытым, уже без затемнения и со старым содержимым.
  document.addEventListener('htmx:historyRestore', function () {
    var dialog = getDialog();
    if (!dialog) return;
    dialog.removeAttribute('open');
    dialog.replaceChildren();
  });
  // Содержимое убираем, чтобы опрос чатов остановился вместе с окном. Событие close не всплывает.
  document.addEventListener('close', function (e) {
    if (e.target === getDialog()) e.target.replaceChildren();
  }, true);
  document.addEventListener('click', function (e) {
    var dialog = getDialog();
    if (!dialog || !dialog.contains(e.target)) return;
    if (e.target === dialog || e.target.closest('[data-close]')) {
      e.preventDefault();
      e.stopPropagation(); // «Отмена» — ссылка: без скрипта она возвращает на прошлую страницу
      dialog.close();
      return;
    }
    var pick = e.target.closest('[data-chat]');
    var field = document.getElementById('f-chats');
    if (!pick || !field) return;
    var chats = field.value.split(/[\s,;]+/).filter(Boolean);
    if (chats.indexOf(pick.dataset.chat) < 0) chats.push(pick.dataset.chat);
    field.value = chats.join(', ');
    dialog.close();
    field.focus();
  }, true);

  // 4. Имя выбранного файла: само поле прозрачное.
  document.addEventListener('change', function (e) {
    var input = e.target;
    if (input.type !== 'file' || !input.files.length) return;
    var box = input.closest('.own-icon, .up');
    var name = box && box.querySelector('[data-file-name]');
    if (name) name.textContent = input.files[0].name;
  });

  // 5. Порядок карточек перетаскиванием. Стрелки работают и без скрипта.
  var dragged = null;
  var before = '';

  function order() {
    return Array.from(document.querySelectorAll('[data-sort] [data-section]')).map(function (ul) {
      return ul.dataset.section + ':' + Array.from(ul.querySelectorAll('[data-card]')).map(function (li) { return li.dataset.card; }).join(',');
    }).join(';');
  }

  document.addEventListener('dragstart', function (e) {
    if (!e.target.matches || !e.target.matches('[data-sort] [data-card]')) return;
    dragged = e.target;
    before = order();
    e.dataTransfer.effectAllowed = 'move';
    e.dataTransfer.setData('text/plain', '');
    dragged.classList.add('dragging');
  });

  document.addEventListener('dragover', function (e) {
    var list = dragged && e.target.closest('[data-sort] .panel-list');
    list = list && list.querySelector('[data-section]');
    if (!list) return;
    e.preventDefault();
    var next = Array.from(list.querySelectorAll('[data-card]')).find(function (li) {
      var r = li.getBoundingClientRect();
      return li !== dragged && e.clientY < r.top + r.height / 2;
    });
    list.insertBefore(dragged, next || null);
  });

  document.addEventListener('drop', function (e) { if (dragged) e.preventDefault(); });

  document.addEventListener('dragend', function () {
    if (!dragged) return;
    dragged.classList.remove('dragging');
    dragged = null;
    var form = document.getElementById('reorder');
    var now = order();
    if (!form || now === before) return;
    form.elements.order.value = now;
    form.requestSubmit();
  });

  // 6. Поток событий закрываем при уходе со страницы. Браузер держит ушедшие страницы в памяти
  //    вместе с соединением, а соединений к одному серверу у него всего шесть.
  if (window.htmx && window.EventSource) {
    var sources = [];
    htmx.createEventSource = function (url) {
      var es = new EventSource(url, { withCredentials: true });
      sources.push(es);
      return es;
    };
    window.addEventListener('pagehide', function () {
      sources.forEach(function (es) { es.close(); });
      sources = [];
    });
    window.addEventListener('pageshow', function (e) { if (e.persisted) location.reload(); });
  }

  // 7. Заголовок свёрнутого блока с кодами показывает, что выбрано.
  document.addEventListener('input', function (e) {
    var box = e.target.closest && e.target.closest('[data-codes]');
    if (!box) return;
    var any = box.querySelector('[data-any]');
    var list = [];
    box.querySelectorAll('input[type=checkbox]:checked').forEach(function (c) {
      var cls = c.closest('.code-class');
      var whole = cls && cls.querySelector('[data-class]');
      if (c !== any && (!whole || whole === c || !whole.checked)) list.push(c.value);
    });
    var other = box.querySelector('input[name=codes]');
    if (other && other.value.trim()) list.push(other.value.trim());
    box.querySelector('[data-codes-now]').textContent = any.checked ? any.dataset.any : list.join(', ') || 'не выбраны';
  });
})();

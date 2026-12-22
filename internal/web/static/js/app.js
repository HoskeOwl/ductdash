// Ductdash: свой JS только там, где без него нельзя.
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
      b.textContent = effective === 'light' ? b.dataset.dark : b.dataset.light;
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

  // Язык сайта сменили: меню и направление письма стоят вне #content, поэтому страницу открываем целиком.
  // Форму с ошибками не трогаем, иначе пропадёт введённое.
  document.addEventListener('htmx:beforeSwap', function (e) {
    var d = e.detail;
    var lang = d.xhr && d.xhr.getResponseHeader('Content-Language');
    if (!lang || lang === root.lang || !d.target || d.target.id !== 'content') return;
    var asked = d.pathInfo && d.pathInfo.finalRequestPath;
    var redirected = asked && new URL(asked, location.href).href.split('#')[0] !== d.xhr.responseURL;
    if (d.requestConfig.verb !== 'get' && !redirected) return;
    d.shouldSwap = false;
    // Страницы, запомненные для кнопки «Назад», остались на прежнем языке.
    [sessionStorage, localStorage].forEach(function (s) { s.removeItem('htmx-history-cache'); });
    location.assign(d.xhr.responseURL);
  });

  // 4. Имя выбранного файла: само поле прозрачное.
  document.addEventListener('change', function (e) {
    var input = e.target;
    if (input.type !== 'file' || !input.files.length) return;
    var box = input.closest('.own-icon, .up');
    var name = box && box.querySelector('[data-file-name]');
    if (name) name.textContent = input.files[0].name;
  });

  // 5. Порядок карточек и проб перетаскиванием. Стрелки работают и без скрипта.
  var dragged = null;
  var before = '';

  function order() {
    return Array.from(document.querySelectorAll('[data-sort] [data-list]')).map(function (ul) {
      return ul.dataset.list + ':' + Array.from(ul.querySelectorAll('[data-item]')).map(function (li) { return li.dataset.item; }).join(',');
    }).join(';');
  }

  document.addEventListener('dragstart', function (e) {
    if (!e.target.matches || !e.target.matches('[data-sort] [data-item]')) return;
    dragged = e.target;
    before = order();
    e.dataTransfer.effectAllowed = 'move';
    e.dataTransfer.setData('text/plain', '');
    dragged.classList.add('dragging');
  });

  document.addEventListener('dragover', function (e) {
    var list = dragged && e.target.closest('[data-sort] .panel-list');
    list = list && list.querySelector('[data-list]');
    if (!list) return;
    e.preventDefault();
    var next = Array.from(list.querySelectorAll('[data-item]')).find(function (li) {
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
    box.querySelector('[data-codes-now]').textContent = any.checked ? any.dataset.any : list.join(', ') || box.dataset.none;
  });

  // 8. Свой цвет карточки выбирают в окне: круг, яркость и текстовое поле показывают один цвет.
  //    В форму он попадает по кнопке «Choose». Без скрипта окна нет, а текстовое поле стоит
  //    в форме, и сервер читает из него #rrggbb.
  function colorParts(el) {
    var box = el && el.closest && el.closest('[data-color]');
    return box && {
      dialog: box.querySelector('[data-color-dialog]'),
      custom: box.querySelector('[data-color-custom]'),
      text: box.querySelector('[data-color-text]'),
      wheel: box.querySelector('[data-color-wheel]'),
      level: box.querySelector('[data-color-level]')
    };
  }

  // Любую запись CSS разбирает сам браузер. Прозрачный цвет плитке не подходит.
  function parseColor(css) {
    var ctx = document.createElement('canvas').getContext('2d');
    ctx.fillStyle = '#000000';
    ctx.fillStyle = css;
    var first = ctx.fillStyle;
    ctx.fillStyle = '#ffffff';
    ctx.fillStyle = css;
    if (ctx.fillStyle !== first) return ''; // запись не принята, остался прежний цвет
    if (/^#[0-9a-f]{6}$/.test(first)) return first;
    ctx.fillRect(0, 0, 1, 1); // oklch() и подобное: берём цвет закрашенной точки
    var p = ctx.getImageData(0, 0, 1, 1).data;
    return p[3] === 255 ? toHex([p[0], p[1], p[2]]) : '';
  }

  function toHex(rgb) {
    return '#' + rgb.map(function (n) { return Math.round(n).toString(16).padStart(2, '0'); }).join('');
  }

  // Тон 0–360, насыщенность и яркость 0–1.
  function hsvToHex(h, s, v) {
    return toHex([5, 3, 1].map(function (n) {
      var k = (n + h / 60) % 6;
      return 255 * (v - v * s * Math.max(0, Math.min(k, 4 - k, 1)));
    }));
  }

  // Ставит точку круга и ползунок по цвету #rrggbb.
  function showOnWheel(c, hex) {
    var rgb = [1, 3, 5].map(function (i) { return parseInt(hex.slice(i, i + 2), 16) / 255; });
    var r = rgb[0], g = rgb[1], b = rgb[2];
    var v = Math.max(r, g, b), d = v - Math.min(r, g, b);
    var h = !d ? 0 : v === r ? ((g - b) / d + 6) % 6 : v === g ? (b - r) / d + 2 : (r - g) / d + 4;
    c.level.value = Math.round(v * 100);
    placeDot(c, h * 60, v ? d / v : 0, v);
  }

  function placeDot(c, h, s, v) {
    var a = h * Math.PI / 180;
    c.wheel.dataset.h = h;
    c.wheel.dataset.s = s;
    c.wheel.style.setProperty('--x', 50 + 50 * s * Math.sin(a) + '%');
    c.wheel.style.setProperty('--y', 50 - 50 * s * Math.cos(a) + '%');
    c.wheel.style.setProperty('--level', v);
  }

  // Цвет в окне. Пустой hex — запись в поле не разобрана.
  function setDraft(c, hex) {
    if (hex) c.dialog.querySelector('[data-color-draft]').style.background = hex;
    if (hex) showError(c, false);
  }

  function showError(c, on) {
    c.dialog.querySelector('[data-color-error]').hidden = !on;
    if (on) c.text.setAttribute('aria-invalid', 'true');
    else c.text.removeAttribute('aria-invalid');
  }

  // Цвет из круга и ползунка — в текстовое поле.
  function fromWheel(c) {
    var v = c.level.value / 100;
    c.wheel.style.setProperty('--level', v);
    c.text.value = hsvToHex(+c.wheel.dataset.h, +c.wheel.dataset.s, v);
    setDraft(c, c.text.value);
  }

  // Готовый цвет — в форму.
  function setCustom(c, hex) {
    c.custom.value = hex;
    c.custom.checked = true;
    c.custom.parentElement.querySelector('[data-color-swatch]').style.background = hex;
    c.custom.parentElement.querySelector('[data-color-code]').textContent = hex;
  }

  // Окно начинает с прежнего своего цвета, а если его нет, с выбранного готового.
  function openColor(c) {
    var now = document.querySelector('[data-color] input[name=color]:checked');
    var hex = parseColor(c.custom.value !== 'custom' ? c.custom.value
      : now && now !== c.custom ? now.value : c.text.value) || '#ffffff';
    c.text.value = hex;
    showOnWheel(c, hex);
    setDraft(c, hex);
    c.dialog.showModal();
  }

  function applyColor(c) {
    var hex = parseColor(c.text.value);
    if (!hex) {
      showError(c, true);
      c.text.focus();
      return;
    }
    setCustom(c, hex);
    c.dialog.close();
    c.custom.dispatchEvent(new Event('input', { bubbles: true })); // для предпросмотра
  }

  function initColors() {
    document.querySelectorAll('[data-color-custom]:checked').forEach(function (el) {
      var c = colorParts(el);
      var hex = el.value === 'custom' && parseColor(c.text.value);
      if (hex) setCustom(c, hex);
    });
  }
  initColors();
  document.addEventListener('htmx:afterSettle', initColors);
  // В сохранённой странице окно могло остаться открытым, уже без затемнения.
  document.addEventListener('htmx:historyRestore', function () {
    document.querySelectorAll('[data-color-dialog]').forEach(function (d) { d.removeAttribute('open'); });
    initColors();
  });

  // Стрелки перебирают цвета, и окно им мешало бы. Окно открывают нажатие и пробел.
  var arrow = false;
  document.addEventListener('keydown', function (e) {
    arrow = /^Arrow/.test(e.key);
    var c = e.key === 'Enter' && colorParts(e.target);
    if (!c || (e.target !== c.text && e.target !== c.level)) return;
    e.preventDefault(); // Enter в окне выбирает цвет, а не сохраняет карточку
    applyColor(c);
  });
  document.addEventListener('keyup', function () { arrow = false; });

  document.addEventListener('click', function (e) {
    var c = colorParts(e.target);
    if (!c) return;
    if (e.target === c.custom) {
      if (arrow) return;
      e.preventDefault(); // до «Choose» остаётся прежний выбор
      openColor(c);
    } else if (e.target.closest('[data-color-apply]')) {
      applyColor(c);
    } else if (e.target === c.dialog || e.target.closest('[data-color-cancel]')) {
      c.dialog.close();
    }
  });

  document.addEventListener('input', function (e) {
    var c = colorParts(e.target);
    if (!c) return;
    var hex;
    if (e.target === c.level) {
      fromWheel(c);
    } else if (e.target === c.text) {
      hex = parseColor(c.text.value);
      setDraft(c, hex);
      if (hex) showOnWheel(c, hex);
    } else if (e.target === c.custom && c.custom.value === 'custom') {
      setCustom(c, parseColor(c.text.value) || '#ffffff'); // дошли стрелками, цвета ещё нет
    }
  }, true); // раньше htmx: предпросмотр отправит уже новый цвет

  // Закончили ввод: rgb(), tomato и прочее показываем как #rrggbb, в этом виде цвет и хранится.
  document.addEventListener('change', function (e) {
    var c = colorParts(e.target);
    if (!c || e.target !== c.text) return;
    var hex = parseColor(c.text.value);
    if (hex) c.text.value = hex;
  });

  function pickOnWheel(c, e) {
    var r = c.wheel.getBoundingClientRect();
    var x = (e.clientX - r.left) / r.width * 2 - 1;
    var y = (e.clientY - r.top) / r.height * 2 - 1;
    if (c.level.value === '0') c.level.value = 100; // на чёрном круге выбирать нечего
    placeDot(c, (Math.atan2(x, -y) * 180 / Math.PI + 360) % 360, Math.min(1, Math.hypot(x, y)), 1);
    fromWheel(c);
  }

  document.addEventListener('pointerdown', function (e) {
    var c = e.button === 0 && colorParts(e.target);
    if (!c || !c.wheel.contains(e.target)) return;
    e.preventDefault();
    c.wheel.setPointerCapture(e.pointerId);
    pickOnWheel(c, e);
  });
  document.addEventListener('pointermove', function (e) {
    var c = colorParts(e.target);
    if (c && e.target === c.wheel && c.wheel.hasPointerCapture(e.pointerId)) pickOnWheel(c, e);
  });
})();

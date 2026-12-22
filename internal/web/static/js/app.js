// Ductdash: custom JS only where it is unavoidable.
// Pages work without the script: the theme is changed with a regular POST /prefs form.
(function () {
  'use strict';
  var root = document.documentElement;

  // 1. Width check. The server guessed the variant from the headers (there is no hw_view cookie yet).
  //    If the guess is wrong, we set the cookie and reload the page once.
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

  // 2. Theme: we change the attribute at once and save the choice without a reload.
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

  // With the "same as system" theme only the browser knows the button label on the phone.
  syncToggles(root.dataset.theme);
  // After an htmx navigation the menu and buttons arrive anew.
  document.addEventListener('htmx:afterSettle', function () { syncToggles(root.dataset.theme); });

  // 3. Dialogs: delete confirmation and "Find chatId". Without the script the same blocks open as pages.
  //    We look up the dialog anew every time: on "Back" htmx replaces the whole body contents,
  //    and a reference to the previous element would lead nowhere.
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
  // In a saved page the dialog may have stayed open, without the backdrop and with old contents.
  document.addEventListener('htmx:historyRestore', function () {
    var dialog = getDialog();
    if (!dialog) return;
    dialog.removeAttribute('open');
    dialog.replaceChildren();
  });
  // We remove the contents so that chat polling stops together with the dialog. The close event does not bubble.
  document.addEventListener('close', function (e) {
    if (e.target === getDialog()) e.target.replaceChildren();
  }, true);
  document.addEventListener('click', function (e) {
    var dialog = getDialog();
    if (!dialog || !dialog.contains(e.target)) return;
    if (e.target === dialog || e.target.closest('[data-close]')) {
      e.preventDefault();
      e.stopPropagation(); // "Cancel" is a link: without the script it returns to the previous page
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

  // The site language was changed: the menu and text direction are outside #content, so we open the whole page.
  // We leave a form with errors alone, otherwise the input would be lost.
  document.addEventListener('htmx:beforeSwap', function (e) {
    var d = e.detail;
    var lang = d.xhr && d.xhr.getResponseHeader('Content-Language');
    if (!lang || lang === root.lang || !d.target || d.target.id !== 'content') return;
    var asked = d.pathInfo && d.pathInfo.finalRequestPath;
    var redirected = asked && new URL(asked, location.href).href.split('#')[0] !== d.xhr.responseURL;
    if (d.requestConfig.verb !== 'get' && !redirected) return;
    d.shouldSwap = false;
    // The pages remembered for the "Back" button are still in the previous language.
    [sessionStorage, localStorage].forEach(function (s) { s.removeItem('htmx-history-cache'); });
    location.assign(d.xhr.responseURL);
  });

  // 4. Name of the selected file: the field itself is transparent.
  document.addEventListener('change', function (e) {
    var input = e.target;
    if (input.type !== 'file' || !input.files.length) return;
    var box = input.closest('.own-icon, .up');
    var name = box && box.querySelector('[data-file-name]');
    if (name) name.textContent = input.files[0].name;
  });

  // Slack has no messages without sound: selecting its first channel in a group switches quiet hours to the digest.
  // The previous mode returns with the channel cleared, unless the mode was changed by hand.
  document.addEventListener('change', function (e) {
    var form = e.target.form;
    if (!form || form.id !== 'group-form') return;
    if (e.target.name === 'quiet_mode') { delete form.dataset.autoDigest; return; }
    if (!e.target.matches('[data-no-silent]')) return;
    var count = form.querySelectorAll('[data-no-silent]:checked').length;
    var silent = form.querySelector('[name=quiet_mode][value=silent]');
    if (count === 1 && e.target.checked && silent.checked) {
      form.querySelector('[name=quiet_mode][value=defer]').checked = true;
      form.dataset.autoDigest = '1';
    } else if (!count && form.dataset.autoDigest) {
      silent.checked = true;
      delete form.dataset.autoDigest;
    }
  });

  // 5. Order of cards and probes by dragging. The arrows work without the script too.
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

  // 6. We close the event stream when leaving the page. The browser keeps left pages in memory
  //    together with the connection, and it has only six connections per server.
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

  // 7. The heading of the collapsed codes section shows what is selected.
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

  // 8. A custom card color is selected in a dialog: the wheel, brightness and text field show the same color.
  //    It gets into the form on "Choose". Without the script there is no dialog, the text field sits
  //    in the form, and the server reads #rrggbb from it.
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

  // The browser itself parses any CSS notation. A transparent color does not suit a tile.
  function parseColor(css) {
    var ctx = document.createElement('canvas').getContext('2d');
    ctx.fillStyle = '#000000';
    ctx.fillStyle = css;
    var first = ctx.fillStyle;
    ctx.fillStyle = '#ffffff';
    ctx.fillStyle = css;
    if (ctx.fillStyle !== first) return ''; // the notation was not accepted, the previous color stayed
    if (/^#[0-9a-f]{6}$/.test(first)) return first;
    ctx.fillRect(0, 0, 1, 1); // oklch() and the like: we take the color of the painted pixel
    var p = ctx.getImageData(0, 0, 1, 1).data;
    return p[3] === 255 ? toHex([p[0], p[1], p[2]]) : '';
  }

  function toHex(rgb) {
    return '#' + rgb.map(function (n) { return Math.round(n).toString(16).padStart(2, '0'); }).join('');
  }

  // Hue 0–360, saturation and brightness 0–1.
  function hsvToHex(h, s, v) {
    return toHex([5, 3, 1].map(function (n) {
      var k = (n + h / 60) % 6;
      return 255 * (v - v * s * Math.max(0, Math.min(k, 4 - k, 1)));
    }));
  }

  // Sets the wheel point and the slider from a #rrggbb color.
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

  // The color in the dialog. An empty hex means the text field could not be parsed.
  function setDraft(c, hex) {
    if (hex) c.dialog.querySelector('[data-color-draft]').style.background = hex;
    if (hex) showError(c, false);
  }

  function showError(c, on) {
    c.dialog.querySelector('[data-color-error]').hidden = !on;
    if (on) c.text.setAttribute('aria-invalid', 'true');
    else c.text.removeAttribute('aria-invalid');
  }

  // Color from the wheel and slider goes to the text field.
  function fromWheel(c) {
    var v = c.level.value / 100;
    c.wheel.style.setProperty('--level', v);
    c.text.value = hsvToHex(+c.wheel.dataset.h, +c.wheel.dataset.s, v);
    setDraft(c, c.text.value);
  }

  // The finished color goes to the form.
  function setCustom(c, hex) {
    c.custom.value = hex;
    c.custom.checked = true;
    c.custom.parentElement.querySelector('[data-color-swatch]').style.background = hex;
    c.custom.parentElement.querySelector('[data-color-code]').textContent = hex;
  }

  // The dialog starts with the previous custom color, or with the selected preset if there is none.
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
    c.custom.dispatchEvent(new Event('input', { bubbles: true })); // for the preview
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
  // In a saved page the dialog may have stayed open, without the backdrop.
  document.addEventListener('htmx:historyRestore', function () {
    document.querySelectorAll('[data-color-dialog]').forEach(function (d) { d.removeAttribute('open'); });
    initColors();
  });

  // Arrow keys go through the colors, and a dialog would get in their way. A click and the space bar open it.
  var arrow = false;
  document.addEventListener('keydown', function (e) {
    arrow = /^Arrow/.test(e.key);
    var c = e.key === 'Enter' && colorParts(e.target);
    if (!c || (e.target !== c.text && e.target !== c.level)) return;
    e.preventDefault(); // Enter in the dialog selects the color instead of saving the card
    applyColor(c);
  });
  document.addEventListener('keyup', function () { arrow = false; });

  document.addEventListener('click', function (e) {
    var c = colorParts(e.target);
    if (!c) return;
    if (e.target === c.custom) {
      if (arrow) return;
      e.preventDefault(); // until "Choose" the previous selection stays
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
      setCustom(c, parseColor(c.text.value) || '#ffffff'); // reached with the arrow keys, there is no color yet
    }
  }, true); // before htmx: the preview will send the new color

  // Input finished: we show rgb(), tomato and the rest as #rrggbb, the form in which the color is stored.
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
    if (c.level.value === '0') c.level.value = 100; // there is nothing to choose on a black wheel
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

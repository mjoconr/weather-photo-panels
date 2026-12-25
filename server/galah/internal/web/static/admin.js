/* galah admin: stable hide/restore, large-photo dialog, load more. No dependencies. */
(function () {
  'use strict';
  var reduceMotion = !!(window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches);
  var grid = document.getElementById('grid');
  var viewer = document.getElementById('viewer');
  var toastEl = document.getElementById('toast');

  function qa(sel, root) { return Array.prototype.slice.call((root || document).querySelectorAll(sel)); }

  // ---- confirm() on forms that ask for it (replaces inline onsubmit; CSP forbids inline JS) ----
  document.addEventListener('submit', function (e) {
    var msg = e.target.getAttribute && e.target.getAttribute('data-confirm');
    if (msg && !window.confirm(msg)) { e.preventDefault(); }
  }, true);

  // ---- copy token ----
  document.addEventListener('click', function (e) {
    var b = e.target.closest && e.target.closest('[data-copy]');
    if (!b) { return; }
    var src = document.querySelector(b.getAttribute('data-copy'));
    if (!src) { return; }
    var done = function () { var t = b.textContent; b.textContent = 'Copied'; setTimeout(function () { b.textContent = t; }, 1500); };
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(src.textContent).then(done);
    } else {
      var r = document.createRange(); r.selectNodeContents(src);
      var sel = window.getSelection(); sel.removeAllRanges(); sel.addRange(r);
      try { document.execCommand('copy'); done(); } catch (err) { /* selection stays highlighted */ }
    }
  });

  // ---- toast with optional Undo (never takes focus, never blocks) ----
  var toastTimer = 0;
  function toast(text, undo) {
    if (!toastEl) { return; }
    clearTimeout(toastTimer);
    toastEl.textContent = '';
    var span = document.createElement('span');
    span.textContent = text;
    toastEl.appendChild(span);
    if (undo) {
      var u = document.createElement('button');
      u.type = 'button'; u.textContent = 'Undo';
      u.addEventListener('click', function () { hideToast(); undo(); });
      toastEl.appendChild(u);
    }
    var x = document.createElement('button');
    x.type = 'button'; x.className = 'x'; x.textContent = '\u00d7'; x.setAttribute('aria-label', 'Dismiss');
    x.addEventListener('click', hideToast);
    toastEl.appendChild(x);
    toastEl.hidden = false;
    toastTimer = setTimeout(hideToast, 8000);
  }
  function hideToast() { if (toastEl) { toastEl.hidden = true; } clearTimeout(toastTimer); }

  function postJSON(url, params) {
    return fetch(url, {
      method: 'POST', credentials: 'same-origin',
      headers: { 'Accept': 'application/json', 'Content-Type': 'application/x-www-form-urlencoded' },
      body: params
    }).then(function (res) {
      return res.json().catch(function () { return {}; }).then(function (j) {
        if (!res.ok || j.ok === false) { throw new Error(j.error || ('HTTP ' + res.status)); }
        return j;
      });
    });
  }

  function setCounts(c) {
    if (!c) { return; }
    qa('[data-count="visible"]').forEach(function (el) { el.textContent = c.visible; });
    qa('[data-count="hidden"]').forEach(function (el) { el.textContent = c.hidden; });
    qa('[data-count="dups"]').forEach(function (el) { el.textContent = c.dups; });
  }

  // ---- stable layout changes: FLIP-animate the other cards into their new places ----
  function flip(mutate) {
    var y = window.scrollY;
    var cards = qa('.card, .pair', grid);
    var before = reduceMotion ? [] : cards.map(function (c) { return c.getBoundingClientRect(); });
    mutate();
    if (window.scrollY !== y) { window.scrollTo(0, y); } // never let the page jump
    if (reduceMotion) { return; }
    cards.forEach(function (c, i) {
      if (!c.isConnected) { return; }
      var a = before[i], b = c.getBoundingClientRect();
      var dx = a.left - b.left, dy = a.top - b.top;
      if (!dx && !dy) { return; }
      c.style.transition = 'none';
      c.style.transform = 'translate(' + dx + 'px,' + dy + 'px)';
      void c.offsetWidth;
      c.style.transition = 'transform .22s ease';
      c.style.transform = '';
      setTimeout(function () { c.style.transition = ''; }, 260);
    });
  }

  function liveCard(el, dir) {
    var n = el[dir];
    while (n && (!(n.classList.contains('card') || n.classList.contains('pair')) || n.classList.contains('leaving'))) { n = n[dir]; }
    return n;
  }
  function focusCard(card) {
    var t = card && card.querySelector('.thumb');
    if (t) { t.focus({ preventScroll: true }); } else if (grid) { grid.focus({ preventScroll: true }); }
  }
  function syncEmpty() {
    var empty = document.getElementById('empty');
    if (empty && grid) { empty.hidden = qa('.card, .pair', grid).length > 0; }
  }

  // Remove a card: fade it, reflow the rest without moving the page, and move focus sensibly.
  function removeCard(card) {
    var rec = { card: card, next: liveCard(card, 'nextElementSibling') };
    var focusTarget = rec.next || liveCard(card, 'previousElementSibling');
    card.classList.add('leaving');
    var finish = function () {
      flip(function () { card.remove(); syncEmpty(); });
      if (!viewer || !viewer.open) { focusCard(focusTarget); }
    };
    if (reduceMotion) { finish(); } else { setTimeout(finish, 190); }
    return rec;
  }
  function reinsertCard(rec) {
    var card = rec.card;
    flip(function () {
      card.classList.remove('leaving');
      card.classList.add('entering');
      var form = card.querySelector('form.js-act');
      var btn = form && form.querySelector('button'); if (btn) { btn.disabled = false; }
      if (rec.next && rec.next.parentNode === grid) { grid.insertBefore(card, rec.next); } else { grid.appendChild(card); }
      syncEmpty();
    });
    requestAnimationFrame(function () { requestAnimationFrame(function () { card.classList.remove('entering'); }); });
  }

  // hide / restore via fetch; opts.beforeRemove runs once the server said yes
  function act(form, opts) {
    var card = form.closest('.card');
    var url = form.getAttribute('action');
    var hiding = /\/hide$/.test(url);
    var btn = form.querySelector('button');
    if (btn) { btn.disabled = true; }
    return postJSON(url, new URLSearchParams(new FormData(form))).then(function (res) {
      setCounts(res.counts);
      if (opts && opts.beforeRemove) { opts.beforeRemove(); }
      var rec = removeCard(card);
      toast(hiding ? 'Photo hidden' : 'Photo restored', function () {
        var inverse = hiding ? url.replace(/\/hide$/, '/restore') : url.replace(/\/restore$/, '/hide');
        postJSON(inverse, new URLSearchParams(new FormData(form))).then(function (r2) {
          setCounts(r2.counts);
          reinsertCard(rec);
          toast(hiding ? 'Photo is visible again' : 'Photo is hidden again');
        }).catch(function (err) { toast('Could not undo: ' + err.message); });
      });
      return true;
    }).catch(function (err) {
      if (btn) { btn.disabled = false; }
      toast('Could not update the photo (' + err.message + ')');
      return false;
    });
  }

  document.addEventListener('submit', function (e) {
    var f = e.target;
    if (e.defaultPrevented || !f.classList || !f.classList.contains('js-act') || !grid) { return; }
    e.preventDefault();
    act(f);
  });

  // ---- duplicates: keep both / merge, without leaving the page ----
  document.addEventListener('submit', function (e) {
    var f = e.target;
    if (e.defaultPrevented || !f.classList || !f.classList.contains('js-pair') || !grid) { return; }
    e.preventDefault();
    var pair = f.closest('.pair');
    qa('button', pair).forEach(function (b) { b.disabled = true; });
    postJSON(f.getAttribute('action'), new URLSearchParams(new FormData(f))).then(function (res) {
      setCounts(res.counts);
      removeCard(pair);
      toast(f.getAttribute('data-done') || 'Done');
    }).catch(function (err) {
      qa('button', pair).forEach(function (b) { b.disabled = false; });
      toast('Could not update (' + err.message + ')');
    });
  });

  // ---- filter selects submit themselves (the Filter button remains for no-JS) ----
  qa('select[data-autosubmit]').forEach(function (sel) {
    sel.addEventListener('change', function () { sel.form.submit(); });
  });

  // ---- load more (appends; nothing above moves) ----
  function loadMore(link) {
    if (!link || link.getAttribute('aria-busy') === 'true') { return Promise.resolve(); }
    link.setAttribute('aria-busy', 'true');
    var url = link.getAttribute('href') + (link.getAttribute('href').indexOf('?') < 0 ? '?' : '&') + 'fragment=1';
    return fetch(url, { credentials: 'same-origin', headers: { 'Accept': 'text/html' } }).then(function (res) {
      if (!res.ok) { throw new Error('HTTP ' + res.status); }
      return res.text();
    }).then(function (html) {
      var tpl = document.createElement('template');
      tpl.innerHTML = html;
      var first = null;
      qa('.card', tpl.content).forEach(function (c) {
        if (document.getElementById(c.id)) { return; }
        grid.appendChild(c);
        if (!first) { first = c; }
      });
      var next = tpl.content.querySelector('[data-more]');
      var wrap = document.getElementById('more-wrap');
      wrap.textContent = '';
      if (next) { wrap.appendChild(next); }
      syncEmpty();
      if (first && document.activeElement === document.body) { /* keep the page where it is */ }
    }).catch(function (err) {
      link.removeAttribute('aria-busy');
      toast('Could not load more photos (' + err.message + ')');
    });
  }
  document.addEventListener('click', function (e) {
    var l = e.target.closest && e.target.closest('[data-more]');
    if (!l || !grid) { return; }
    e.preventDefault();
    loadMore(l);
  });

  // ---- large photo dialog (native <dialog>) ----
  if (!grid || !viewer || typeof viewer.showModal !== 'function') { return; }
  var vImg = document.getElementById('v-img');
  var vTitle = document.getElementById('v-title');
  var vSub = document.getElementById('v-sub');
  var vCap = document.getElementById('v-cap');
  var vAct = document.getElementById('v-act');
  var vPrev = document.getElementById('v-prev');
  var vNext = document.getElementById('v-next');
  var vFeeds = document.getElementById('v-feeds');
  var vSources = document.getElementById('v-sources');
  var vDup = document.getElementById('v-dup');
  var current = null;
  var infoSeq = 0;
  var openScroll = 0;

  function cardsNow() { return qa('.card:not(.leaving)', grid); }
  function fullURL(card) { return card.querySelector('.thumb').getAttribute('href'); }

  function show(card) {
    current = card;
    var d = card.dataset;
    vTitle.textContent = d.sender || '(no sender)';
    vSub.textContent = [d.when, d.group].filter(Boolean).join(' \u00b7 ');
    vCap.textContent = d.caption || '';
    vImg.classList.add('loading');
    vImg.alt = (d.sender ? 'Photo from ' + d.sender : 'Photo') + (d.when ? ', ' + d.when : '');
    vImg.onload = vImg.onerror = function () { vImg.classList.remove('loading'); };
    vImg.src = fullURL(card);
    var hidden = d.hidden === 'true';
    vAct.textContent = hidden ? 'Restore' : 'Hide';
    vAct.className = 'mini ' + (hidden ? 'sec' : 'bad');
    vAct.disabled = false;
    var list = cardsNow(), i = list.indexOf(card);
    vPrev.disabled = i <= 0;
    vNext.disabled = i < 0 || (i >= list.length - 1 && !document.querySelector('[data-more]'));
    [list[i - 1], list[i + 1]].forEach(function (n) { if (n) { var p = new Image(); p.src = fullURL(n); } });
    loadInfo(card);
  }

  // Sources and per-feed switches for the photo on show. The panel has a fixed height, so
  // arriving data never moves the picture.
  function renderInfo(info, card) {
    vFeeds.textContent = '';
    (info.feeds || []).forEach(function (f) {
      var l = document.createElement('label'); l.className = 'chk sm';
      var c = document.createElement('input'); c.type = 'checkbox'; c.checked = !!f.shown;
      var t = document.createElement('span'); t.textContent = f.name + (f.override ? ' (set by hand)' : '');
      c.addEventListener('change', function () { toggleFeed(card, f, c); });
      l.appendChild(c); l.appendChild(t); vFeeds.appendChild(l);
    });
    vSources.textContent = '';
    (info.sources || []).forEach(function (s) {
      var li = document.createElement('li');
      var b = document.createElement('b'); b.textContent = s.chat; li.appendChild(b);
      var m = document.createElement('small');
      m.textContent = [s.sender, s.when, s.account ? 'via ' + s.account : ''].filter(Boolean).join(' \u00b7 ');
      li.appendChild(m); vSources.appendChild(li);
    });
    vDup.hidden = info.dup_state !== 'possible';
    vDup.textContent = info.dup_state === 'possible' ? 'Possible duplicate - review it under Duplicates.' : '';
  }
  function loadInfo(card) {
    var seq = ++infoSeq;
    vFeeds.textContent = ''; vSources.textContent = ''; vDup.hidden = true;
    fetch('/admin/photos/' + card.dataset.id + '/info', { credentials: 'same-origin', headers: { 'Accept': 'application/json' } })
      .then(function (r) { return r.json(); })
      .then(function (info) { if (seq === infoSeq && info.ok) { renderInfo(info, card); } })
      .catch(function () { /* the picture still works without the details */ });
  }
  function toggleFeed(card, f, box) {
    var params = new URLSearchParams();
    params.set('feed', f.id); params.set('shown', box.checked ? '1' : '0');
    var url = '/admin/photos/' + card.dataset.id + '/feeds';
    box.disabled = true;
    postJSON(url, params).then(function (info) {
      if (current === card) { renderInfo(info, card); }
      var still = (info.feeds || []).some(function (x) { return x.id === f.id && x.shown; });
      if (grid.getAttribute('data-feed') === f.id && !still) { // this view is that feed's photos: it leaves the grid
        closeViewer();
        var rec = removeCard(card);
        toast('Removed from ' + f.name, function () {
          var p2 = new URLSearchParams(); p2.set('feed', f.id); p2.set('shown', '1');
          postJSON(url, p2).then(function () { reinsertCard(rec); }).catch(function (err) { toast('Could not undo: ' + err.message); });
        });
      }
    }).catch(function (err) {
      box.checked = !box.checked; box.disabled = false;
      toast('Could not update (' + err.message + ')');
    });
  }

  function openViewer(card) {
    if (!viewer.open) {
      openScroll = window.scrollY;
      document.documentElement.classList.add('modal-open');
      viewer.showModal();
    }
    show(card);
  }
  function closeViewer() {
    if (viewer.open) { viewer.close(); }
    window.scrollTo(0, openScroll);
  }
  function go(delta) {
    var list = cardsNow(), i = list.indexOf(current), n = list[i + delta];
    if (n) { show(n); return; }
    var more = document.querySelector('[data-more]');
    if (delta > 0 && more) {
      loadMore(more).then(function () {
        var l2 = cardsNow(), j = l2.indexOf(current);
        if (l2[j + 1]) { show(l2[j + 1]); }
      });
    }
  }

  grid.addEventListener('click', function (e) {
    var a = e.target.closest('a.thumb');
    if (!a || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) { return; }
    e.preventDefault();
    openViewer(a.closest('.card'));
  });
  viewer.addEventListener('click', function (e) { if (e.target === viewer) { closeViewer(); } }); // backdrop
  document.getElementById('v-close').addEventListener('click', closeViewer);
  vPrev.addEventListener('click', function () { go(-1); });
  vNext.addEventListener('click', function () { go(1); });
  viewer.addEventListener('keydown', function (e) {
    if (e.key === 'ArrowLeft') { e.preventDefault(); go(-1); }
    else if (e.key === 'ArrowRight') { e.preventDefault(); go(1); }
  });
  vAct.addEventListener('click', function () {
    var form = current && current.querySelector('form.js-act');
    if (!form) { return; }
    vAct.disabled = true;
    act(form, { beforeRemove: closeViewer }).then(function (ok) { if (!ok && viewer.open) { vAct.disabled = false; } });
  });
  viewer.addEventListener('close', function () {
    // Esc, backdrop, X and hide all end here: put the page back exactly where it was.
    document.documentElement.classList.remove('modal-open');
    window.scrollTo(0, openScroll);
    vImg.removeAttribute('src');
    infoSeq++;
    if (current && current.isConnected && !current.classList.contains('leaving')) { focusCard(current); }
    window.scrollTo(0, openScroll);
  });

  // ---- primary label, description, sender and photo date in the viewer ----
  (function () {
    var form = document.getElementById('v-meta');
    if (!form || !viewer) { return; }
    var box = form.closest('.v-edit');
    var fLabel = document.getElementById('m-label');
    var fDesc = document.getElementById('m-desc');
    var fSender = document.getElementById('m-sender');
    var fDate = document.getElementById('m-date');
    var prevCap = document.getElementById('m-prev-cap');
    var prevFrom = document.getElementById('m-prev-from');
    var status = document.getElementById('m-status');
    var reset = document.getElementById('m-reset');
    var fwd = document.getElementById('m-fwd');
    var meta = null, metaID = '', seq = 0;

    function plural(n, u) { return n === 1 ? u : u + 's'; }
    function ymd(s) { var p = /^(\d{4})-(\d{2})-(\d{2})$/.exec(s || ''); return p ? Date.UTC(+p[1], +p[2] - 1, +p[3]) : NaN; }
    function addMonths(d, n) {
      var y = d.getUTCFullYear(), m = d.getUTCMonth() + n;
      y += Math.floor(m / 12); m = ((m % 12) + 12) % 12;
      var last = new Date(Date.UTC(y, m + 1, 0)).getUTCDate();
      return Date.UTC(y, m, Math.min(d.getUTCDate(), last));
    }
    // Same steps as the server's LabelAgeText.
    function labelText(l, date) {
      if (!l.birth_date) { return l.name; }
      var b = new Date(ymd(l.birth_date)), p = new Date(ymd(date));
      if (isNaN(b) || isNaN(p) || p < b) { return l.name; }
      var days = Math.round((p - b) / 86400000);
      if (days === 0) { return l.name + ' newborn'; }
      if (days < 14) { return l.name + ' aged ' + days + ' ' + plural(days, 'day'); }
      if (days < 91) { var w = Math.floor(days / 7); return l.name + ' aged ' + w + ' ' + plural(w, 'week'); }
      var months = (p.getUTCFullYear() - b.getUTCFullYear()) * 12 + p.getUTCMonth() - b.getUTCMonth();
      if (months > 0 && p < addMonths(b, months)) { months--; }
      if (months < 24) { months = Math.max(months, 3); return l.name + ' aged ' + months + ' ' + plural(months, 'month'); }
      var y = Math.floor(months / 12);
      return l.name + ' aged ' + y + ' ' + plural(y, 'year');
    }
    function preview() {
      if (!meta) { return; }
      var desc = fDesc.value.trim(), cap = desc;
      var l = (meta.labels || []).filter(function (x) { return String(x.id) === fLabel.value; })[0];
      if (l && l.show_on_frame) {
        var pre = labelText(l, fDate.value || meta.taken_date);
        cap = desc ? pre + ' \u2014 ' + desc : pre;
      }
      prevCap.textContent = cap || '(no caption)';
      var who = fSender.value.trim() || meta.original_sender;
      prevFrom.textContent = who ? 'from ' + who : '';
    }
    function fill(m) {
      meta = m;
      var keep = fLabel.value;
      fLabel.textContent = '';
      var none = document.createElement('option'); none.value = ''; none.textContent = '(none)'; fLabel.appendChild(none);
      (m.labels || []).forEach(function (l) {
        var o = document.createElement('option'); o.value = String(l.id);
        o.textContent = l.name + (l.show_on_frame ? '' : ' (not on frame)');
        fLabel.appendChild(o);
      });
      fLabel.value = m.label_id ? String(m.label_id) : '';
      if (fLabel.selectedIndex < 0) { fLabel.value = keep && fLabel.querySelector('option[value="' + keep + '"]') ? keep : ''; }
      fDesc.value = m.description || '';
      fSender.value = m.sender_overridden ? m.sender : '';
      fSender.placeholder = m.original_sender ? 'original: ' + m.original_sender : '(no sender)';
      fDate.value = m.taken_date || '';
      reset.hidden = !(m.description_edited && m.description !== m.original_caption);
      fwd.hidden = !m.forwarded;
      box.hidden = false;
      preview();
    }
    function load(card) {
      var id = card.dataset.id, n = ++seq;
      metaID = id; meta = null; status.textContent = '';
      fetch('/admin/photos/' + id + '/meta', { credentials: 'same-origin', headers: { 'Accept': 'application/json' } })
        .then(function (r) { return r.json(); })
        .then(function (m) { if (n === seq && m.ok) { fill(m); } })
        .catch(function () { /* the picture still works without the editor */ });
    }
    function cardOf(id) { return document.getElementById('p-' + id); }
    function applyCard(m) {
      var card = cardOf(m.id);
      if (!card) { return; }
      card.dataset.caption = m.frame_caption || '';
      card.dataset.sender = m.sender || '';
      card.dataset.when = m.when || card.dataset.when;
      var who = card.querySelector('.who'); if (who) { who.textContent = m.sender || '(no sender)'; }
      var when = card.querySelector('.when'); if (when && m.when) { when.textContent = m.when; }
      var tags = card.querySelector('.tags');
      if (tags) {
        qa('.tag.lbl', tags).forEach(function (t) { t.remove(); });
        if (m.label_text) { var t = document.createElement('span'); t.className = 'tag lbl'; t.textContent = m.label_text; tags.appendChild(t); }
      }
      if (current === card) {
        vTitle.textContent = m.sender || '(no sender)';
        vSub.textContent = [card.dataset.when, card.dataset.group].filter(Boolean).join(' \u00b7 ');
        vCap.textContent = m.frame_caption || '';
      }
    }
    function save(extra) {
      if (!metaID) { return; }
      var params = new URLSearchParams();
      params.set('label_id', fLabel.value);
      params.set('description', fDesc.value);
      params.set('sender', fSender.value);
      params.set('taken_date', fDate.value);
      if (extra) { params.set(extra, '1'); }
      status.textContent = 'Saving\u2026';
      postJSON('/admin/photos/' + metaID + '/meta', params).then(function (m) {
        if (m.id !== metaID) { return; }
        fill(m); applyCard(m);
        status.textContent = 'Saved';
        setTimeout(function () { if (status.textContent === 'Saved') { status.textContent = ''; } }, 2500);
      }).catch(function (err) { status.textContent = 'Could not save (' + err.message + ')'; });
    }
    ['input', 'change'].forEach(function (ev) { form.addEventListener(ev, preview); });
    form.addEventListener('submit', function (e) { e.preventDefault(); save(); });
    reset.addEventListener('click', function () { save('reset_description'); });
    // Load the editor whenever the viewer shows another photo.
    var img = document.getElementById('v-img');
    var lastSrc = '';
    new MutationObserver(function () {
      var card = current;
      if (viewer.open && card && (card.dataset.id !== metaID || img.getAttribute('src') !== lastSrc)) {
        lastSrc = img.getAttribute('src');
        load(card);
      }
    }).observe(img, { attributes: true, attributeFilter: ['src'] });
    viewer.addEventListener('keydown', function (e) {
      var t = e.target;
      if (t && (t.tagName === 'INPUT' || t.tagName === 'SELECT' || t.tagName === 'TEXTAREA') && (e.key === 'ArrowLeft' || e.key === 'ArrowRight')) {
        e.stopPropagation();
      }
    }, true);
  })();
})();

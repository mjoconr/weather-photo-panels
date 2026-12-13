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
  var vFrames = document.getElementById('v-frames');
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

  // Sources and per-frame switches for the photo on show. The panel has a fixed height, so
  // arriving data never moves the picture.
  function renderInfo(info, card) {
    vFrames.textContent = '';
    (info.frames || []).forEach(function (f) {
      var l = document.createElement('label'); l.className = 'chk sm';
      var c = document.createElement('input'); c.type = 'checkbox'; c.checked = !!f.shown;
      var t = document.createElement('span'); t.textContent = f.name + (f.override ? ' (set by hand)' : '');
      c.addEventListener('change', function () { toggleFrame(card, f, c); });
      l.appendChild(c); l.appendChild(t); vFrames.appendChild(l);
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
    vFrames.textContent = ''; vSources.textContent = ''; vDup.hidden = true;
    fetch('/admin/photos/' + card.dataset.id + '/info', { credentials: 'same-origin', headers: { 'Accept': 'application/json' } })
      .then(function (r) { return r.json(); })
      .then(function (info) { if (seq === infoSeq && info.ok) { renderInfo(info, card); } })
      .catch(function () { /* the picture still works without the details */ });
  }
  function toggleFrame(card, f, box) {
    var params = new URLSearchParams();
    params.set('frame', f.id); params.set('shown', box.checked ? '1' : '0');
    var url = '/admin/photos/' + card.dataset.id + '/frames';
    box.disabled = true;
    postJSON(url, params).then(function (info) {
      if (current === card) { renderInfo(info, card); }
      var still = (info.frames || []).some(function (x) { return x.id === f.id && x.shown; });
      if (grid.getAttribute('data-frame') === f.id && !still) { // this view is that frame's photos: it leaves the grid
        closeViewer();
        var rec = removeCard(card);
        toast('Removed from ' + f.name, function () {
          var p2 = new URLSearchParams(); p2.set('frame', f.id); p2.set('shown', '1');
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
})();

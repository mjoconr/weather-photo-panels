/* galah upload page: explicit feed choice, drag and drop (including Apple Photos), previews. */
(function () {
  'use strict';
  var form = document.getElementById('upload-form');
  if (!form) { return; }

  var input = document.getElementById('photo-input');
  var zone = document.getElementById('dropzone');
  var queue = document.getElementById('queue');
  var queueNote = document.getElementById('queue-note');
  var cards = document.getElementById('feed-cards');
  var locked = document.getElementById('dest-locked');
  var changeBtn = document.getElementById('change-feed');
  var also = document.getElementById('also');
  var summary = document.getElementById('dest-summary');
  var btn = document.getElementById('upload-btn');
  var result = document.getElementById('up-result');
  var files = []; // queued File objects
  var busy = false;

  function qa(sel, root) { return Array.prototype.slice.call((root || document).querySelectorAll(sel)); }
  function radios() { return qa('input[type=radio][name=feed]', form); }
  function chosen() {
    var r = radios().filter(function (x) { return x.checked; })[0];
    return r || null;
  }
  function alsoChosen() {
    var main = chosen();
    return qa('input[name=also]', form).filter(function (x) { return x.checked && (!main || x.value !== main.value); });
  }
  function quote(s) { return '\u201c' + s + '\u201d'; }

  function refresh() {
    var main = chosen();
    var names = main ? [main.dataset.name] : [];
    alsoChosen().forEach(function (x) { names.push(x.dataset.name); });
    qa('.feed-card', form).forEach(function (c) {
      var i = c.querySelector('input');
      c.classList.toggle('on', !!i && i.checked);
    });
    // "also" list hides the chosen feed itself
    qa('input[name=also]', form).forEach(function (x) {
      var row = x.closest('label');
      var hide = !!main && x.value === main.value;
      if (hide) { x.checked = false; }
      if (row) { row.hidden = hide; }
    });
    if (also) { also.hidden = !main || radios().length < 2; }
    if (summary) {
      summary.textContent = names.length ? names.map(quote).join(' and ') : 'No feed chosen yet';
      summary.classList.toggle('none', !names.length);
    }
    var n = files.length;
    var label;
    if (!main) { label = 'Choose a feed first'; }
    else if (!n && !(input.files && input.files.length)) { label = 'Add photos to upload'; }
    else { label = 'Upload ' + (n || input.files.length) + ' photo' + ((n || input.files.length) === 1 ? '' : 's') + ' to ' + names.map(quote).join(' + '); }
    btn.textContent = label;
    btn.disabled = busy || !main || (!n && !(input.files && input.files.length));
  }

  form.addEventListener('change', function (e) {
    if (e.target && (e.target.name === 'feed' || e.target.name === 'also')) { refresh(); }
  });

  if (changeBtn) {
    changeBtn.addEventListener('click', function () {
      if (locked) { locked.hidden = true; }
      if (cards) { cards.hidden = false; }
      var c = chosen();
      if (c) { c.focus(); }
    });
  }

  // ---- queue ----
  var imageExt = /\.(jpe?g|png|webp|gif|heic|heif|hif)$/i;
  function looksLikeImage(f) {
    if (f.type && /^image\//i.test(f.type)) { return true; }
    if (!f.type && imageExt.test(f.name || '')) { return true; }
    return !f.type && !f.name; // promise file with no metadata: let the server decide
  }
  function isHEIC(f) {
    return /hei[cf]/i.test(f.type || '') || /\.(heic|heif|hif)$/i.test(f.name || '');
  }
  function sizeText(n) {
    if (n >= 1048576) { return (n / 1048576).toFixed(1) + ' MB'; }
    return Math.max(1, Math.round(n / 1024)) + ' KB';
  }

  function addFiles(list) {
    var skipped = 0;
    Array.prototype.forEach.call(list || [], function (f) {
      if (!f || !looksLikeImage(f)) { skipped++; return; }
      var dup = files.some(function (g) { return g.name === f.name && g.size === f.size && g.lastModified === f.lastModified; });
      if (!dup) { files.push(f); }
    });
    if (skipped) {
      queueNote.hidden = false;
      queueNote.textContent = skipped + ' item' + (skipped === 1 ? ' was' : 's were') + ' not an image and ' + (skipped === 1 ? 'was' : 'were') + ' left out.';
    }
    syncInput();
    drawQueue();
  }

  // Keep the native input in step so a plain form submit sends the dropped files too.
  function syncInput() {
    if (typeof DataTransfer === 'undefined') { return; }
    try {
      var dt = new DataTransfer();
      files.forEach(function (f) { dt.items.add(f); });
      input.files = dt.files;
    } catch (e) { /* older browser: XHR path still sends the queue */ }
  }

  function drawQueue() {
    queue.textContent = '';
    files.forEach(function (f, idx) {
      var li = document.createElement('li');
      li.className = 'q-item';
      li.dataset.idx = String(idx);
      var thumb = document.createElement('span');
      thumb.className = 'q-thumb';
      var img = document.createElement('img');
      img.alt = '';
      var fallback = function () {
        thumb.textContent = isHEIC(f) ? 'HEIC' : 'Photo';
        thumb.classList.add('q-noimg');
      };
      if (isHEIC(f) && !/^((?!chrome|chromium|crios).)*safari/i.test(navigator.userAgent)) {
        fallback(); // Chrome cannot draw HEIC; the server converts it
      } else if (window.URL && URL.createObjectURL) {
        img.onerror = fallback;
        img.src = URL.createObjectURL(f);
        thumb.appendChild(img);
      } else { fallback(); }
      var info = document.createElement('span');
      info.className = 'q-info';
      var nm = document.createElement('b');
      nm.textContent = f.name || 'Photo';
      var meta = document.createElement('small');
      meta.textContent = sizeText(f.size) + (isHEIC(f) ? ' \u00b7 HEIC' : '');
      var st = document.createElement('small');
      st.className = 'q-status';
      info.appendChild(nm); info.appendChild(meta); info.appendChild(st);
      var rm = document.createElement('button');
      rm.type = 'button';
      rm.className = 'sec q-remove';
      rm.textContent = 'Remove';
      rm.setAttribute('aria-label', 'Remove ' + (f.name || 'photo'));
      rm.addEventListener('click', function () {
        files.splice(idx, 1);
        syncInput(); drawQueue();
      });
      var bar = document.createElement('span');
      bar.className = 'q-bar';
      li.appendChild(thumb); li.appendChild(info); li.appendChild(rm); li.appendChild(bar);
      queue.appendChild(li);
    });
    refresh();
  }

  input.addEventListener('change', function () {
    // The picker replaces the queue with what was picked, plus anything dropped earlier.
    addFiles(input.files);
  });

  // ---- drag and drop ----
  var depth = 0;
  function hasFiles(dt) {
    if (!dt) { return false; }
    if (dt.types) {
      for (var i = 0; i < dt.types.length; i++) {
        if (dt.types[i] === 'Files' || dt.types[i] === 'application/x-moz-file') { return true; }
      }
    }
    return false;
  }
  ['dragenter', 'dragover'].forEach(function (ev) {
    zone.addEventListener(ev, function (e) {
      if (!hasFiles(e.dataTransfer)) { return; }
      e.preventDefault();
      e.dataTransfer.dropEffect = 'copy';
      zone.classList.add('over');
    });
  });
  zone.addEventListener('dragleave', function () { zone.classList.remove('over'); });
  zone.addEventListener('drop', function (e) {
    zone.classList.remove('over');
    var dt = e.dataTransfer;
    if (!dt) { return; }
    e.preventDefault();
    var got = [];
    if (dt.items && dt.items.length) {
      for (var i = 0; i < dt.items.length; i++) {
        var it = dt.items[i];
        if (it.kind === 'file') {
          var f = it.getAsFile();
          if (f) { got.push(f); }
        }
      }
    }
    if (!got.length && dt.files) { got = Array.prototype.slice.call(dt.files); }
    if (!got.length) {
      queueNote.hidden = false;
      queueNote.textContent = 'That drag did not include a photo file. Try \u201cChoose photos\u201d, or drag the photo to the Desktop first and then here.';
      return;
    }
    addFiles(got);
  });
  // Dropping outside the zone must not navigate away from the page.
  ['dragover', 'drop'].forEach(function (ev) {
    document.addEventListener(ev, function (e) { if (hasFiles(e.dataTransfer) && !zone.contains(e.target)) { e.preventDefault(); } });
  });
  void depth;

  // ---- upload one photo per request, so each gets its own result and progress ----
  function uploadOne(f, idx, fields) {
    return new Promise(function (resolve) {
      var li = queue.querySelector('li[data-idx="' + idx + '"]');
      var st = li && li.querySelector('.q-status');
      var bar = li && li.querySelector('.q-bar');
      var fd = new FormData();
      Object.keys(fields).forEach(function (k) {
        if (Array.isArray(fields[k])) { fields[k].forEach(function (v) { fd.append(k, v); }); }
        else { fd.append(k, fields[k]); }
      });
      fd.append('photo', f, f.name || 'photo');
      var xhr = new XMLHttpRequest();
      xhr.open('POST', form.action);
      xhr.setRequestHeader('Accept', 'application/json');
      xhr.upload.onprogress = function (e) {
        if (bar && e.lengthComputable) { bar.style.width = Math.round(100 * e.loaded / e.total) + '%'; }
      };
      xhr.onload = function () {
        var res = null;
        try { res = JSON.parse(xhr.responseText); } catch (e) { /* not JSON */ }
        if (bar) { bar.style.width = '100%'; }
        if (xhr.status === 200 && res) {
          if (li) { li.classList.add(res.errors && res.errors.length ? 'bad' : 'ok'); }
          if (st) { st.textContent = res.message || 'Done'; }
          resolve(res);
        } else {
          if (li) { li.classList.add('bad'); }
          if (st) { st.textContent = (res && res.message) || ('Upload failed (' + xhr.status + ')'); }
          resolve({ added: 0, duplicates: 0, errors: [(res && res.message) || ('HTTP ' + xhr.status)] });
        }
      };
      xhr.onerror = function () {
        if (li) { li.classList.add('bad'); }
        if (st) { st.textContent = 'Upload failed: network error'; }
        resolve({ added: 0, duplicates: 0, errors: ['network error'] });
      };
      xhr.send(fd);
    });
  }

  form.addEventListener('submit', function (e) {
    if (!window.XMLHttpRequest || !window.FormData || !files.length) { return; } // plain submit
    e.preventDefault();
    var main = chosen();
    if (!main || busy) { refresh(); return; }
    var fields = {
      feeds_set: '1', feed_choice: '1', feed: [main.value].concat(alsoChosen().map(function (x) { return x.value; })),
      sender: form.elements.sender.value, caption: form.elements.caption.value,
      condition: form.elements.condition.value, daypart: form.elements.daypart.value
    };
    busy = true;
    refresh();
    result.hidden = true;
    var totals = { added: 0, duplicates: 0, errors: [] };
    var chain = Promise.resolve();
    files.forEach(function (f, idx) {
      chain = chain.then(function () { return uploadOne(f, idx, fields); }).then(function (r) {
        totals.added += r.added || 0;
        totals.duplicates += r.duplicates || 0;
        (r.errors || []).forEach(function (x) { totals.errors.push(x); });
      });
    });
    chain.then(function () {
      busy = false;
      var names = [main.dataset.name].concat(alsoChosen().map(function (x) { return x.dataset.name; }));
      var msg = 'Added ' + totals.added + ' photo' + (totals.added === 1 ? '' : 's') + ' to ' + names.map(quote).join(' and ') + '.';
      if (totals.duplicates) { msg += ' ' + totals.duplicates + ' already existed.'; }
      if (totals.errors.length) { msg += ' Problems: ' + totals.errors.join('; '); }
      result.textContent = msg;
      result.hidden = false;
      result.classList.toggle('bad', totals.errors.length > 0);
      btn.disabled = true;
      btn.textContent = 'Uploaded';
    });
  });

  // Start: a single feed is preselected by the server; several feeds start unchosen unless locked.
  if (cards && !cards.hidden && radios().length > 1 && !chosen()) {
    /* nothing preselected */
  }
  refresh();
})();


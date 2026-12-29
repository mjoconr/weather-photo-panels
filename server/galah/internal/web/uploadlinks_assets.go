package web

const phoneCSS = `/* Phone upload page (/u/<token>): large, widely spaced touch targets. */
*{box-sizing:border-box}
html{-webkit-text-size-adjust:100%}
body{margin:0;background:#fbf6ee;color:#1f2a22;font:19px/1.45 -apple-system,system-ui,"Segoe UI",Roboto,sans-serif;overflow-x:hidden}
.wrap{max-width:560px;margin:0 auto;padding:calc(18px + env(safe-area-inset-top)) 18px calc(28px + env(safe-area-inset-bottom))}
.head{text-align:center;margin:6px 0 22px}
.kicker{margin:0;font-size:1.15rem;color:#5b5446;font-weight:600}
h1{margin:4px 0 0;font-size:2rem;line-height:1.2;color:#234d32;overflow-wrap:anywhere}
h2{font-size:1.3rem;margin:0 0 12px}
.hint{color:#5b5446;text-align:center;margin:14px 4px 0;font-size:1rem}
.msg{border-radius:16px;padding:16px 18px;margin:0 0 20px;font-weight:600;font-size:1.1rem}
.msg.good{background:#e3f1e6;border:2px solid #7fb08a;color:#1d5530}
.msg.bad{background:#fbe6e2;border:2px solid #d98b80;color:#8a2a24}
.file-input{position:absolute;width:1px;height:1px;opacity:0;overflow:hidden;clip:rect(0 0 0 0)}
.pick{margin:0 0 26px}
.big-btn{display:flex;align-items:center;justify-content:center;gap:12px;width:100%;min-height:84px;border-radius:22px;border:0;font:inherit;font-size:1.45rem;font-weight:700;cursor:pointer;text-align:center;padding:14px 18px;-webkit-tap-highlight-color:transparent}
.big-btn .ico{font-size:1.8rem}
.choose{background:#2f6b45;color:#fff;box-shadow:0 3px 0 #1d4a2e}
.choose:active{transform:translateY(2px);box-shadow:none}
.file-input:focus-visible + .choose{outline:4px solid #e8a33d;outline-offset:3px}
.add{background:#c0552f;color:#fff;box-shadow:0 3px 0 #8a3a1e;margin-top:28px;min-height:88px}
.add:disabled{background:#d9d1c3;color:#6f6758;box-shadow:none;cursor:default}
.queue-box{background:#fff;border:2px solid #eadfcd;border-radius:20px;padding:16px;margin:0 0 26px}
.queue{list-style:none;margin:0;padding:0;display:flex;flex-direction:column;gap:14px}
.q{display:flex;align-items:center;gap:14px;padding:10px;border-radius:16px;background:#fbf6ee;border:2px solid #efe5d5}
.q img,.q .badge{width:76px;height:76px;border-radius:12px;object-fit:cover;flex:none;background:#eadfcd}
.q .badge{display:flex;align-items:center;justify-content:center;font-weight:800;color:#5b5446;font-size:1rem}
.q .info{flex:1;min-width:0}
.q .name{display:block;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;font-size:1rem}
.q .state{display:block;font-weight:700;margin-top:4px}
.q .state.ok{color:#1d6b36}
.q .state.err{color:#a8332f}
.q .bar{height:10px;border-radius:6px;background:#eadfcd;margin-top:8px;overflow:hidden}
.q .bar i{display:block;height:100%;width:0;background:#2f6b45}
.q .rm{flex:none;min-width:64px;min-height:64px;border-radius:16px;border:2px solid #d9cbb5;background:#fff;font:inherit;font-size:1.6rem;color:#8a2a24;cursor:pointer}
.details{display:flex;flex-direction:column;gap:20px}
.field{display:flex;flex-direction:column;gap:8px;font-weight:600}
.field small{font-weight:400;color:#5b5446}
.field input{font:inherit;min-height:64px;padding:12px 16px;border-radius:16px;border:2px solid #d9cbb5;background:#fff;width:100%}
.field input:focus{outline:3px solid #e8a33d;border-color:#c0552f}
.done{text-align:center;background:#fff;border:2px solid #7fb08a;border-radius:22px;padding:26px 18px;margin-top:10px}
.done-tick{font-size:3.4rem;color:#1d6b36;margin:0}
.done h2{font-size:1.6rem;color:#1d5530}
.done-note{color:#5b5446}
.done .big-btn{margin-top:22px}
[hidden]{display:none !important}
.setup{background:#fff;border:2px solid #eadfcd;border-radius:22px;padding:20px 18px;margin:30px 0 0}
.setup h2{color:#234d32;text-align:center;margin:0 0 10px}
.setup-text{margin:0 0 10px;color:#3d3830}
.steps{margin:8px 0 16px;padding-left:1.5em}
.steps li{margin:6px 0}
.btn-row{display:flex;gap:12px;flex-wrap:wrap}
.mid-btn{flex:1 1 150px;display:flex;align-items:center;justify-content:center;min-height:64px;border-radius:18px;font:inherit;font-size:1.2rem;font-weight:700;text-decoration:none;cursor:pointer;padding:10px 14px;-webkit-tap-highlight-color:transparent}
.mid-btn.copy{background:#fff;color:#234d32;border:2px solid #2f6b45}
.mid-btn.shortcut{background:#2f6b45;color:#fff;border:2px solid #2f6b45;box-shadow:0 3px 0 #1d4a2e}
.mid-btn:active{transform:translateY(2px);box-shadow:none}
.mid-btn:focus-visible{outline:4px solid #e8a33d;outline-offset:3px}
.copy-status{min-height:1.4em;margin:10px 0 0;text-align:center;font-weight:600;color:#1d5530}
.link-text{margin:6px 0 0;text-align:center;font-size:.9rem;color:#5b5446;word-break:break-all;-webkit-user-select:all;user-select:all}
`

const phoneJS = `/* Phone upload page: queue with previews, one photo per request, progress and summary.
   Without this script the form posts normally and the server answers with a message. */
(function () {
  'use strict';
  var form = document.getElementById('phone-form');
  if (!form || !window.FormData || !window.XMLHttpRequest) { return; }
  var input = document.getElementById('photo-input');
  var box = document.getElementById('queue-box');
  var list = document.getElementById('queue');
  var count = document.getElementById('queue-count');
  var addBtn = document.getElementById('add-btn');
  var sender = document.getElementById('sender');
  var caption = document.getElementById('caption');
  var done = document.getElementById('done');
  var moreBtn = document.getElementById('more-btn');
  var flash = document.getElementById('flash');
  var feed = form.getAttribute('data-feed');
  var linkSender = form.getAttribute('data-sender') || '';
  var storeKey = 'galah-upload-sender:' + location.pathname;
  var items = []; // {file, li, state, img}
  var busy = false;

  function q(s) { return '\u201c' + s + '\u201d'; }
  function photos(n) { return n + ' photo' + (n === 1 ? '' : 's'); }

  // Sender: starts as the link's default sender (or its label). A name typed on this
  // phone is remembered and used next time.
  try {
    var saved = localStorage.getItem(storeKey);
    if (saved) { sender.value = saved; }
    sender.addEventListener('change', function () {
      var v = sender.value.trim();
      if (v && v !== linkSender) { localStorage.setItem(storeKey, v); }
      else { localStorage.removeItem(storeKey); }
    });
  } catch (e) { /* private mode */ }

  function isHeic(f) {
    return /hei[cf]/i.test(f.type || '') || /\.hei[cf]$/i.test(f.name || '');
  }

  function refresh() {
    var n = items.length;
    box.hidden = n === 0;
    count.textContent = n ? photos(n) + ' chosen' : '';
    addBtn.textContent = n ? 'Add ' + photos(n) + ' to ' + q(feed) : 'Add photos to ' + q(feed);
    addBtn.disabled = busy || n === 0;
  }

  function remove(it) {
    if (busy) { return; }
    items = items.filter(function (x) { return x !== it; });
    if (it.li.parentNode) { it.li.parentNode.removeChild(it.li); }
    refresh();
  }

  function add(file) {
    var li = document.createElement('li');
    li.className = 'q';
    var img = document.createElement('img');
    img.alt = '';
    var badge = document.createElement('span');
    badge.className = 'badge';
    badge.textContent = isHeic(file) ? 'HEIC' : 'Photo';
    var showBadge = function () { if (img.parentNode) { img.parentNode.replaceChild(badge, img); } };
    img.onerror = showBadge;
    try { img.src = URL.createObjectURL(file); } catch (e) { img = badge; }
    var info = document.createElement('span');
    info.className = 'info';
    var name = document.createElement('span');
    name.className = 'name';
    name.textContent = file.name || 'Photo';
    var state = document.createElement('span');
    state.className = 'state';
    var bar = document.createElement('span');
    bar.className = 'bar';
    var fill = document.createElement('i');
    bar.appendChild(fill);
    info.appendChild(name);
    info.appendChild(state);
    info.appendChild(bar);
    var rm = document.createElement('button');
    rm.type = 'button';
    rm.className = 'rm';
    rm.setAttribute('aria-label', 'Remove ' + (file.name || 'photo'));
    rm.innerHTML = '&times;';
    li.appendChild(img);
    li.appendChild(info);
    li.appendChild(rm);
    var it = { file: file, li: li, state: state, fill: fill, bar: bar, rm: rm };
    rm.addEventListener('click', function () { remove(it); });
    list.appendChild(li);
    items.push(it);
  }

  input.addEventListener('change', function () {
    if (flash) { flash.hidden = true; }
    done.hidden = true;
    form.hidden = false;
    Array.prototype.forEach.call(input.files || [], add);
    input.value = '';
    refresh();
  });

  function uploadOne(it, retried) {
    return new Promise(function (resolve) {
      var xhr = new XMLHttpRequest();
      var fd = new FormData();
      fd.append('photo', it.file, it.file.name || 'photo');
      fd.append('sender', sender.value.trim());
      fd.append('caption', caption.value.trim());
      xhr.open('POST', form.getAttribute('action'));
      xhr.setRequestHeader('Accept', 'application/json');
      xhr.upload.onprogress = function (e) {
        if (e.lengthComputable) { it.fill.style.width = Math.round(e.loaded / e.total * 100) + '%'; }
      };
      function finish(ok, text) {
        it.state.textContent = text;
        it.state.className = 'state ' + (ok ? 'ok' : 'err');
        it.fill.style.width = ok ? '100%' : '0';
        resolve(ok);
      }
      xhr.onload = function () {
        var body = {};
        try { body = JSON.parse(xhr.responseText); } catch (e) { /* not JSON */ }
        if (xhr.status === 429 && !retried) {
          var wait = Math.min(parseInt(xhr.getResponseHeader('Retry-After') || '5', 10) || 5, 30);
          it.state.textContent = 'Waiting a moment\u2026';
          setTimeout(function () { uploadOne(it, true).then(resolve); }, wait * 1000);
          return;
        }
        if (xhr.status >= 200 && xhr.status < 300 && body.ok) {
          finish(true, body.duplicates ? '\u2713 Already there' : '\u2713 Added');
        } else {
          finish(false, '\u2717 ' + (body.message || body.error || 'Could not add'));
        }
      };
      xhr.onerror = function () { finish(false, '\u2717 No connection'); };
      it.state.textContent = 'Adding\u2026';
      xhr.send(fd);
    });
  }

  form.addEventListener('submit', function (e) {
    if (!window.Promise) { return; } // very old browser: normal form post
    e.preventDefault();
    if (busy || !items.length) { return; }
    busy = true;
    refresh();
    items.forEach(function (it) { it.rm.hidden = true; });
    var ok = 0, already = 0, failed = 0;
    var chain = Promise.resolve();
    items.forEach(function (it) {
      chain = chain.then(function () {
        return uploadOne(it, false).then(function (good) {
          if (!good) { failed++; }
          else if (it.state.textContent.indexOf('Already') >= 0) { already++; }
          else { ok++; }
        });
      });
    });
    chain.then(function () {
      busy = false;
      try {
        var v = sender.value.trim();
        if (v && v !== linkSender) { localStorage.setItem(storeKey, v); }
      } catch (e) { /* ignore */ }
      if (failed === 0) {
        form.hidden = true;
        done.hidden = false;
        var total = ok + already;
        document.getElementById('done-text').textContent = 'Added ' + photos(ok) + ' to ' + feed +
          (already ? (ok ? '. ' : '') + already + ' ' + (already === 1 ? 'was' : 'were') + ' already there' : '') + (ok || !already ? '' : '');
        if (!ok && already) { document.getElementById('done-text').textContent = already + (already === 1 ? ' photo was' : ' photos were') + ' already in ' + feed; }
        document.getElementById('done-note').textContent = total ? 'Thank you!' : '';
        items = [];
        list.innerHTML = '';
      } else {
        items.forEach(function (it) {
          it.rm.hidden = it.state.className.indexOf('ok') >= 0;
        });
        addBtn.textContent = 'Try again (' + photos(failed) + ' not added)';
      }
      refresh();
      if (failed) { addBtn.disabled = false; }
    });
  });

  moreBtn.addEventListener('click', function () {
    done.hidden = true;
    form.hidden = false;
    caption.value = '';
    refresh();
    input.click();
  });

  refresh();
})();
`

const phoneCopyJS = `
/* Tapping Add Shortcut copies this page's upload link to the clipboard before the shortcut downloads.
   The shortcut reads the link from the clipboard the first time it runs, so nothing has to be pasted.
   Copy link does the same, as a backup. */
(function () {
  'use strict';
  var linkEl = document.getElementById('page-link');
  var status = document.getElementById('copy-status');
  if (!linkEl) { return; }
  var link = (linkEl.textContent || '').trim() || (location.origin + location.pathname);

  function selectLink() {
    try {
      var range = document.createRange();
      range.selectNodeContents(linkEl);
      var sel = window.getSelection();
      sel.removeAllRanges();
      sel.addRange(range);
    } catch (e) { /* ignore */ }
  }

  function fallback() {
    var ok = false;
    var ta = document.createElement('textarea');
    ta.value = link;
    ta.setAttribute('readonly', '');
    ta.style.position = 'fixed';
    ta.style.top = '0';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    try {
      ta.select();
      ta.setSelectionRange(0, link.length);
      ok = document.execCommand('copy');
    } catch (e) { ok = false; }
    document.body.removeChild(ta);
    return ok;
  }

  function report(ok, fromAdd) {
    if (!status) { return; }
    if (ok) {
      status.textContent = fromAdd
        ? 'Link copied. Open the shortcut and tap Add Shortcut. The first time Send Photos runs, it remembers this link.'
        : 'Link copied. Run Send Photos and it will pick up this link.';
    } else {
      selectLink();
      status.textContent = 'Could not copy automatically. Touch and hold the link below to copy it.';
    }
  }

  function copy(fromAdd) {
    if (navigator.clipboard && window.isSecureContext && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(link).then(function () { report(true, fromAdd); }, function () { report(fallback(), fromAdd); });
      return;
    }
    report(fallback(), fromAdd);
  }

  var copyBtn = document.getElementById('copy-link');
  var addBtn = document.getElementById('add-shortcut');
  if (copyBtn) { copyBtn.addEventListener('click', function () { copy(false); }); }
  // Runs inside the tap, so the clipboard write is allowed, and lets the download go ahead.
  if (addBtn) { addBtn.addEventListener('click', function () { copy(true); }); }
})();
`

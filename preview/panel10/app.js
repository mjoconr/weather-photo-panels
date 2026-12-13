// 10.1" JC8012P4A1C photo frame preview: 800x1280 portrait.
// Photos: /api/photos (galah photos.json via preview/serve.py, or bundled samples).
// Weather: /api/weather (display.json + forecast.json). Optional: with no weather
// the frame runs photo-only. Behaviour follows docs/DESIGN-10IN-JC8012P4A1.md.
(function () {
  "use strict";

  var W = 800, H = 1280;
  var STALE_S = 20 * 60;
  var WAKE_MS = 30000;
  var state = {
    photos: [], frame: { slide_seconds: 30, night_start: "21:00", night_end: "06:00", timezone: "" },
    photoSource: "", photoError: null, index: -1, flip: false, slideTimer: null,
    weather: null, weatherError: null, strip: "on", night: "auto", wakeUntil: 0
  };
  var stage = document.getElementById("stage");
  // URL options: /10in?strip=off&night=on
  (function () {
    var q = new URLSearchParams(location.search);
    if (q.get("strip") === "off") state.strip = "off";
    if (["auto", "on", "off"].indexOf(q.get("night")) >= 0) state.night = q.get("night");
  })();

  function num(v) { return typeof v === "number" && isFinite(v) ? v : null; }
  function f0(v) { v = num(v); return v === null ? "--" : String(Math.round(v)); }
  function esc(s) { return String(s == null ? "" : s).replace(/[&<>"]/g, function (c) { return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]; }); }
  var DAYS = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
  var MONTHS = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"];

  // Local time for the frame: galah's frame.timezone if set, else the weather
  // station's UTC offset, else this computer's clock.
  function nowParts() {
    var d = new Date(), tz = state.frame.timezone;
    if (tz) {
      try {
        var parts = {};
        new Intl.DateTimeFormat("en-AU", { timeZone: tz, hour: "numeric", minute: "numeric", weekday: "long", day: "numeric", month: "numeric", hourCycle: "h23" })
          .formatToParts(d).forEach(function (p) { parts[p.type] = p.value; });
        return { h: parseInt(parts.hour, 10) % 24, m: parseInt(parts.minute, 10), dow: DAYS.indexOf(parts.weekday), day: parseInt(parts.day, 10), mon: parseInt(parts.month, 10) - 1 };
      } catch (e) { /* fall through */ }
    }
    var iso = state.weather && state.weather.time && state.weather.time.iso;
    var m = iso && /([+-])(\d{2}):?(\d{2})$/.exec(iso);
    if (m) {
      var off = (m[1] === "-" ? -1 : 1) * (parseInt(m[2], 10) * 60 + parseInt(m[3], 10));
      var s = new Date(d.getTime() + off * 60000);
      return { h: s.getUTCHours(), m: s.getUTCMinutes(), dow: s.getUTCDay(), day: s.getUTCDate(), mon: s.getUTCMonth() };
    }
    return { h: d.getHours(), m: d.getMinutes(), dow: d.getDay(), day: d.getDate(), mon: d.getMonth() };
  }
  function hhmm(s, dflt) { var m = /^(\d{1,2}):(\d{2})/.exec(s || ""); return m ? parseInt(m[1], 10) * 60 + parseInt(m[2], 10) : dflt; }
  function inBlackout() {
    if (state.night === "on") return true;
    if (state.night === "off") return false;
    var p = nowParts(), t = p.h * 60 + p.m;
    var a = hhmm(state.frame.night_start, 21 * 60), b = hhmm(state.frame.night_end, 6 * 60);
    if (a === b) return false;
    return a < b ? (t >= a && t < b) : (t >= a || t < b);
  }
  function clock12(h, m) { return { t: ((h % 12) || 12) + ":" + (m < 10 ? "0" : "") + m, ap: h < 12 ? "am" : "pm" }; }

  function sunIcon(kind) {
    var o = '<svg width="70" height="70" viewBox="0 0 100 100">';
    if (kind === "moon") return o + '<path d="M62 14a36 36 0 1 0 24 52A30 30 0 0 1 62 14z" fill="#F3E9B5"/></svg>';
    var cloud = '<path d="M28 74c-9 0-16-7-16-15 0-8 6-14 13-15 2-10 11-17 21-17 9 0 17 5 20 13 2-1 4-1 6-1 9 0 16 7 16 15 0 11-7 20-16 20H28z" fill="#E4E9F0"/>';
    if (kind === "rain") return o + '<g transform="translate(0 -10)">' + cloud + '</g><g stroke="#7CC8FF" stroke-width="6" stroke-linecap="round"><line x1="34" y1="74" x2="28" y2="90"/><line x1="54" y1="74" x2="48" y2="90"/><line x1="72" y1="74" x2="66" y2="90"/></g></svg>';
    if (kind === "cloud") return o + cloud + "</svg>";
    var rays = [0, 45, 90, 135, 180, 225, 270, 315].map(function (a) { return '<line x1="50" y1="6" x2="50" y2="19" transform="rotate(' + a + ' 50 50)"/>'; }).join("");
    return o + '<g stroke="#FFD24A" stroke-width="7" stroke-linecap="round">' + rays + '</g><circle cx="50" cy="50" r="22" fill="#FFC233"/></svg>';
  }
  function iconFor(precis, night, raining) {
    var p = String(precis || "").toLowerCase();
    if (raining || /rain|shower|storm|thunder|drizzle/.test(p)) return "rain";
    if (night) return "moon";
    if (/^cloudy|overcast|fog|mostly cloudy/.test(p)) return "cloud";
    return "sun";
  }

  // ---------- weather strip ----------
  function hasWeather() { return !!(state.weather && state.weather.current && num(state.weather.current.outTemp) !== null); }
  function renderStrip() {
    var el = document.getElementById("strip");
    if (state.strip === "off" || !hasWeather()) { el.classList.add("hide"); return; }
    el.classList.remove("hide");
    var w = state.weather, c = w.current || {}, t = w.today || {}, days = (w.forecast && w.forecast.days) || [];
    var p = nowParts(), ck = clock12(p.h, p.m);
    var sun = w.sun || {}, mins = p.h * 60 + p.m;
    var night = mins < hhmm(sun.rise, 360) || mins >= hhmm(sun.set, 1200);
    // Third figure: whole-number pressure, or today's high if there is no barometer.
    var third = num(c.barometer) !== null
      ? "<b>" + f0(c.barometer) + " <small>hPa</small></b><span>" + (num(c.barometerTrend3h) === null ? "pressure" : c.barometerTrend3h > 0.5 ? "rising" : c.barometerTrend3h < -0.5 ? "falling" : "steady") + "</span>"
      : "<b>" + f0(t.outTempMax) + "°</b><span>today's high</span>";
    var fc = "";
    if (p.h >= 15 && days[1]) fc = "Tomorrow: " + String(days[1].precis || "").replace(/\.$/, "") + " " + f0(days[1].min) + "–" + f0(days[1].max) + "°";
    else if (days[0]) fc = "Today: " + String(days[0].precis || "").replace(/\.$/, "") + (num(days[0].max) !== null ? ", up to " + f0(days[0].max) + "°" : "");
    var epoch = w.time && num(w.time.epoch), age = epoch === null ? Infinity : Date.now() / 1000 - epoch;
    var at = w.time && w.time.iso ? w.time.iso.substr(11, 5) : "";
    var atTxt = at ? clock12(parseInt(at.substr(0, 2), 10), parseInt(at.substr(3, 2), 10)) : null;
    var live = age <= STALE_S
      ? '<span class="live"><span class="dot"></span>Live</span>'
      : '<span class="live old"><span class="dot"></span>' + (atTxt ? atTxt.t + " " + atTxt.ap : "Old reading") + "</span>";
    el.innerHTML =
      '<div class="r1"><div class="clock">' + ck.t + "<small>" + ck.ap + '</small></div><div class="date"><b>' + DAYS[p.dow] + "</b><span>" + p.day + " " + MONTHS[p.mon] + "</span></div></div>" +
      '<div class="r2"><div class="temp">' + sunIcon(iconFor((days[0] || {}).precis, night, num(c.rainRate) > 0)) + f0(c.outTemp) + "°</div>" +
      '<div class="fig"><b>' + f0(c.outHumidity) + "%</b><span>humidity</span></div>" +
      '<div class="fig">' + third + "</div></div>" +
      '<div class="r3"><span class="fc">' + esc(fc) + "</span>" + live + "</div>";
  }

  // ---------- photos ----------
  function showPhoto(i) {
    if (!state.photos.length) return;
    state.index = ((i % state.photos.length) + state.photos.length) % state.photos.length;
    var p = state.photos[state.index];
    state.flip = !state.flip;
    var on = document.getElementById(state.flip ? "photoA" : "photoB");
    var off = document.getElementById(state.flip ? "photoB" : "photoA");
    on.onload = function () { on.classList.add("show"); off.classList.remove("show"); };
    on.alt = p.caption || "Family photo";
    on.src = p.url;
    var cap = document.getElementById("caption");
    var title = p.caption || "", who = p.sender ? "from " + p.sender : "";
    cap.innerHTML = title || who ? "<b>" + esc(title || who) + "</b>" + (title && who ? "<span>" + esc(who) + "</span>" : "") : "";
    // Preload the next one, as the firmware keeps the next JPEG decoded in PSRAM.
    var next = state.photos[(state.index + 1) % state.photos.length];
    if (next) { var img = new Image(); img.src = next.url; }
    renderInfo();
  }
  function restartSlides() {
    clearInterval(state.slideTimer);
    var secs = Math.max(5, num(state.frame.slide_seconds) || 30);
    state.slideTimer = setInterval(function () { if (!inBlackout()) showPhoto(state.index + 1); }, secs * 1000);
  }

  // ---------- night ----------
  function renderNight() {
    var n = document.getElementById("night"), black = inBlackout();
    n.classList.toggle("on", black);
    var nc = document.getElementById("nightClock");
    if (black && Date.now() < state.wakeUntil) { var p = nowParts(), ck = clock12(p.h, p.m); nc.textContent = ck.t; nc.classList.add("show"); }
    else nc.classList.remove("show");
  }
  document.getElementById("night").addEventListener("click", function () { state.wakeUntil = Date.now() + WAKE_MS; renderNight(); setTimeout(renderNight, WAKE_MS + 50); });

  // ---------- side panel ----------
  function renderInfo() {
    var f = state.frame, p = state.photos[state.index];
    var rows = [
      ["Photos", (state.photoSource === "galah" ? "galah server" : "bundled samples") + " · " + state.photos.length + " photo" + (state.photos.length === 1 ? "" : "s"), state.photoError],
      ["Now showing", p ? (state.index + 1) + " of " + state.photos.length + (p.layout ? " · " + (p.layout === "blur" ? "landscape, blurred backdrop" : "portrait fill") : "") : "--", null],
      ["Slide time", (num(f.slide_seconds) || 30) + " s", null],
      ["Night blackout", (f.night_start || "21:00") + " – " + (f.night_end || "06:00") + (f.timezone ? " " + f.timezone : " local") + (inBlackout() ? " · dark now" : ""), null],
      ["Weather", hasWeather() ? (state.weather.source || "display.json") + (state.weather.error ? " · " + state.weather.error : "") : "none · photo-only", state.weatherError]
    ];
    document.getElementById("info").innerHTML = rows.map(function (r) {
      return "<dt>" + r[0] + "</dt><dd>" + esc(r[1]) + "</dd>" + (r[2] ? '<dd class="warn">' + esc(r[2]) + "</dd>" : "");
    }).join("");
    document.querySelectorAll("[data-strip]").forEach(function (b) { b.classList.toggle("on", b.dataset.strip === state.strip); });
    document.querySelectorAll("[data-night]").forEach(function (b) { b.classList.toggle("on", b.dataset.night === state.night); });
  }

  document.getElementById("panel").addEventListener("click", function (e) {
    var b = e.target.closest("button"); if (!b) return;
    if (b.dataset.strip) state.strip = b.dataset.strip;
    if (b.dataset.night) state.night = b.dataset.night;
    if (b.id === "next") { showPhoto(state.index + 1); restartSlides(); }
    if (b.id === "refresh") { loadPhotos(); loadWeather(); }
    renderStrip(); renderNight(); renderInfo();
  });

  // ---------- scale ----------
  function fit() {
    var s = Math.min((window.innerHeight - 70) / H, (window.innerWidth - 60) / W, 1);
    s = Math.max(0.25, s);
    stage.style.transform = "scale(" + s + ")";
    var wrap = document.getElementById("wrap");
    wrap.style.width = (W * s) + "px"; wrap.style.height = (H * s) + "px";
  }
  window.addEventListener("resize", fit);

  // ---------- data ----------
  function loadPhotos() {
    return fetch("/api/photos", { cache: "no-store" }).then(function (r) { if (!r.ok) throw new Error("HTTP " + r.status); return r.json(); })
      .then(function (d) {
        var firstLoad = !state.photos.length;
        state.photos = Array.isArray(d.photos) ? d.photos : [];
        state.frame = Object.assign({}, state.frame, d.frame || {});
        state.photoSource = d.source; state.photoError = d.error || null;
        if (firstLoad) showPhoto(0); else renderInfo();
        restartSlides();
      })
      .catch(function (err) { state.photoError = "Photos did not load (" + err.message + ")"; renderInfo(); });
  }
  function loadWeather() {
    return fetch("/api/weather", { cache: "no-store" }).then(function (r) { if (!r.ok) throw new Error("HTTP " + r.status); return r.json(); })
      .then(function (d) { state.weather = d; state.weatherError = hasWeather() ? null : (d.error || "no outTemp in display.json"); renderStrip(); renderInfo(); })
      .catch(function (err) { state.weatherError = "Weather did not load (" + err.message + ")"; renderStrip(); renderInfo(); });
  }

  fit(); renderInfo();
  loadPhotos(); loadWeather();
  setInterval(loadWeather, 60000);
  setInterval(loadPhotos, 10 * 60000);
  setInterval(function () { renderStrip(); renderNight(); }, 15000);
  renderNight();
})();

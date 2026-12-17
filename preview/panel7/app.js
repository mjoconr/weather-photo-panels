// 7" JC1060P470C weather console preview: 1024x600, Open Photo + Scrim.
// Reads /api/weather (display.json + forecast.json via preview/serve.py).
// Background scene logic mirrors docs/DESIGN-7IN-JC1060P470.md.
(function () {
  "use strict";

  var W = 1024, H = 600;
  var BG = "/7in/backgrounds/";
  // Scene -> image. The firmware uses a microSD folder per scene (/bg/<scene>/);
  // the preview ships one image each. cloudy falls back to sunny, as on the device
  // when /bg/cloudy/ is empty.
  var SCENES = {
    sunny: { label: "Sunny", img: BG + "sunny-outback.png" },
    cloudy: { label: "Cloudy", img: BG + "sunny-outback.png" },
    rain: { label: "Rain", img: BG + "rainy-bush.png" },
    storm: { label: "Storm", img: BG + "stormy-coast.png" },
    night: { label: "Night", img: BG + "clear-night.png" }
  };
  var VIEWS = [
    { id: "now", label: "Now" },
    { id: "today", label: "Today" },
    { id: "forecast", label: "Forecast" },
    { id: "pwr", label: "Pressure · Wind · Rain" }
  ];
  var ROTATE_MS = 12000;
  var POLL_MS = 60000;
  var STALE_S = 20 * 60;

  var state = { data: null, sceneMode: "auto", viewMode: "auto", view: "now", shownBg: null, bgFlip: false, error: null,
    bgChoice: null, bgDefault: "samples", galah: null, galahPhotos: [], galahIndex: 0, bgNote: null };
  var GALAH_BG_MS = 60000;   // with galah backgrounds, move to the next photo every minute
  state.outlookDemo = null;
  var stage = document.getElementById("stage");
  // URL options for sharing a state: /7in?scene=storm&view=forecast
  (function () {
    var q = new URLSearchParams(location.search), sc = q.get("scene"), vw = q.get("view");
    if (sc && (sc === "auto" || SCENES[sc])) state.sceneMode = sc;
    if (vw && VIEWS.some(function (v) { return v.id === vw; })) { state.view = vw; state.viewMode = vw; }
    var bg = q.get("bg");   // /7in?bg=galah or /7in?bg=samples; otherwise the serve.py default
    if (bg === "galah" || bg === "samples") state.bgChoice = bg;
    var ol = q.get("outlook");   // /7in?outlook=storms: pressure-outlook mockup with demo data
    if (ol && ["settled", "improving", "change", "rain", "storms"].indexOf(ol) >= 0) state.outlookDemo = ol;
    var mp = q.get("moon");   // /7in?moon=first-quarter: force the Today moon cell to that phase (screenshots)
    var mi = ["new", "waxing-crescent", "first-quarter", "waxing-gibbous", "full", "waning-gibbous", "last-quarter", "waning-crescent"].indexOf(mp);
    if (mi >= 0) state.moonDemo = mi / 8;
  })();
  function bgMode() { return state.bgChoice || state.bgDefault || "samples"; }

  // ---------- helpers ----------
  function num(v) { return typeof v === "number" && isFinite(v) ? v : null; }
  function f1(v) { v = num(v); return v === null ? "--" : v.toFixed(1); }
  function f0(v) { v = num(v); return v === null ? "--" : String(Math.round(v)); }
  function esc(s) { return String(s == null ? "" : s).replace(/[&<>"]/g, function (c) { return { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]; }); }
  var DIRS = ["N", "NNE", "NE", "ENE", "E", "ESE", "SE", "SSE", "S", "SSW", "SW", "WSW", "W", "WNW", "NW", "NNW"];
  function compass(deg) { deg = num(deg); return deg === null ? "" : DIRS[Math.round(((deg % 360) + 360) % 360 / 22.5) % 16]; }
  function units() { return (state.data && state.data.units) || {}; }
  function toKmh(v) {
    v = num(v); if (v === null) return null;
    var u = (units().wind || "km/h").toLowerCase();
    if (u === "mph") return v * 1.609; if (u === "m/s") return v * 3.6; if (u === "kt" || u === "knots") return v * 1.852;
    return v;
  }
  // Rain is shown in mm whatever the source uses (WeeWX US/metric often sends cm).
  function rainMm(v) { v = num(v); if (v === null) return null; var u = (units().rain || "cm").toLowerCase(); return u === "cm" ? v * 10 : u === "in" ? v * 25.4 : v; }
  function rateMm(v) { v = num(v); if (v === null) return null; var u = (units().rainRate || "cm/h").toLowerCase(); return u.indexOf("cm") === 0 ? v * 10 : u.indexOf("in") === 0 ? v * 25.4 : v; }
  function mm(v) { v = num(v); return v === null ? "--" : (v >= 10 ? v.toFixed(0) : v.toFixed(1)); }

  // Station-local time: use the UTC offset in display.json time.iso when present.
  function stationOffsetMin() {
    var iso = state.data && state.data.time && state.data.time.iso;
    var m = iso && /([+-])(\d{2}):?(\d{2})$/.exec(iso);
    if (!m) return null;
    return (m[1] === "-" ? -1 : 1) * (parseInt(m[2], 10) * 60 + parseInt(m[3], 10));
  }
  function nowParts() {
    var off = stationOffsetMin();
    var d = new Date();
    if (off === null) return { h: d.getHours(), m: d.getMinutes(), dow: d.getDay(), day: d.getDate(), mon: d.getMonth() };
    var s = new Date(d.getTime() + off * 60000);
    return { h: s.getUTCHours(), m: s.getUTCMinutes(), dow: s.getUTCDay(), day: s.getUTCDate(), mon: s.getUTCMonth() };
  }
  var DOW = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
  var MON = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
  function clock12(h, m) { return ((h % 12) || 12) + ":" + (m < 10 ? "0" : "") + m + " " + (h < 12 ? "am" : "pm"); }
  function hhmmTo12(s) { var m = /^(\d{1,2}):(\d{2})/.exec(s || ""); return m ? clock12(parseInt(m[1], 10), parseInt(m[2], 10)) : "--"; }
  function minutesOf(s, dflt) { var m = /^(\d{1,2}):(\d{2})/.exec(s || ""); return m ? parseInt(m[1], 10) * 60 + parseInt(m[2], 10) : dflt; }

  function forecastDays() { var f = state.data && state.data.forecast; return (f && Array.isArray(f.days)) ? f.days : []; }
  // True when more than half of the next 12 hours falls between sunset and sunrise.
  function outlookMostlyNight() {
    var sun = (state.data && state.data.sun) || {};
    var rise = minutesOf(sun.rise, 6 * 60), set = minutesOf(sun.set, 20 * 60);
    var p = nowParts(), cur = p.h * 60 + p.m, dark = 0;
    for (var m = 0; m < 12 * 60; m += 10) {
      var t = (cur + m) % (24 * 60);
      if (t < rise || t >= set) dark++;
    }
    return dark * 2 > 12 * 6;
  }
  function isNight() {
    var sun = (state.data && state.data.sun) || {};
    var p = nowParts(), t = p.h * 60 + p.m;
    var rise = minutesOf(sun.rise, 6 * 60), set = minutesOf(sun.set, 20 * 60);
    return t < rise || t >= set;
  }

  // ---------- scene selection (same rules as the firmware design) ----------
  function classify() {
    var d = state.data; if (!d) return "sunny";
    var c = d.current || {}, f = forecastDays()[0] || {};
    var precis = String(f.precis || "").toLowerCase();
    var gust = toKmh(num(c.windGust) !== null ? c.windGust : (d.today || {}).windGustMax);
    var rate = num(c.rainRate) || 0;
    var chance = num(f.rainChance) || 0;
    var scene;
    if (/thunder|storm/.test(precis) || (gust !== null && gust >= 50)) scene = "storm";
    else if (rate > 0 || (/rain|shower|drizzle/.test(precis) && chance >= 60)) scene = "rain";
    else if (/^cloudy|overcast|fog|mostly cloudy/.test(precis)) scene = "cloudy";
    else scene = "sunny";
    if (isNight() && scene !== "storm" && !(scene === "rain" && rate > 0)) scene = "night";
    return scene;
  }
  function conditionWord(scene) {
    var f = forecastDays()[0];
    var c = (state.data && state.data.current) || {};
    if (num(c.rainRate) > 0) return "Raining";
    if (scene === "night") return "Night";
    if (f && f.precis) return String(f.precis).replace(/\.$/, "");
    return SCENES[scene].label;
  }

  // ---------- icons ----------
  function icon(kind, size) {
    var s = size || 96, o = '<svg width="' + s + '" height="' + s + '" viewBox="0 0 100 100" style="filter:drop-shadow(0 2px 4px rgba(0,0,0,.6))">';
    var cloud = '<path d="M28 70c-9 0-16-7-16-15 0-8 6-14 13-15 2-10 11-17 21-17 9 0 17 5 20 13 2-1 4-1 6-1 9 0 16 7 16 15 0 11-7 20-16 20H28z" fill="#E4E9F0"/>';
    var sun = '<g stroke="#FFD24A" stroke-width="6" stroke-linecap="round">' + [0, 45, 90, 135, 180, 225, 270, 315].map(function (a) {
      return '<line x1="50" y1="8" x2="50" y2="20" transform="rotate(' + a + ' 50 50)"/>'; }).join("") + '</g><circle cx="50" cy="50" r="22" fill="#FFC233"/>';
    if (kind === "sun") return o + sun + "</svg>";
    if (kind === "moon") return o + '<path d="M62 14a36 36 0 1 0 24 52A30 30 0 0 1 62 14z" fill="#F3E9B5"/><circle cx="24" cy="22" r="2" fill="#fff"/><circle cx="82" cy="30" r="1.6" fill="#fff"/></svg>';
    if (kind === "partly") return o + '<g transform="translate(-14 -14) scale(0.8)">' + sun + "</g>" + '<g transform="translate(8 10) scale(0.9)">' + cloud + "</g></svg>";
    if (kind === "partlynight") return o + '<g transform="translate(-14 -14) scale(0.8)">' + '<path d="M62 14a36 36 0 1 0 24 52A30 30 0 0 1 62 14z" fill="#F3E9B5"/><circle cx="24" cy="22" r="2" fill="#fff"/><circle cx="82" cy="30" r="1.6" fill="#fff"/>' + "</g>" + '<g transform="translate(8 10) scale(0.9)">' + cloud + "</g></svg>";
    if (kind === "cloud") return o + cloud + "</svg>";
    if (kind === "rain") return o + '<g transform="translate(0 -8)">' + cloud + '</g><g stroke="#7CC8FF" stroke-width="5" stroke-linecap="round"><line x1="34" y1="72" x2="28" y2="88"/><line x1="52" y1="72" x2="46" y2="88"/><line x1="70" y1="72" x2="64" y2="88"/></g></svg>';
    return o + '<g transform="translate(0 -10)">' + cloud.replace("#E4E9F0", "#B9C2CF") + '</g><path d="M52 58L38 80h12l-6 16 20-26H52l6-12z" fill="#FFD24A"/></svg>';
  }
  function iconForPrecis(p, night) {
    p = String(p || "").toLowerCase();
    if (/thunder|storm/.test(p)) return "storm";
    if (/rain|shower|drizzle/.test(p)) return "rain";
    if (/partly|mostly sunny|few clouds/.test(p)) return night ? "moon" : "partly";
    if (/cloud|overcast|fog/.test(p)) return "cloud";
    return night ? "moon" : "sun";
  }

  // ---------- rendering ----------
  function setBackground(scene) {
    if (bgMode() === "galah") { setGalahBackground(); return; }
    var img = SCENES[scene].img;
    if (state.shownBg === img) return;
    state.shownBg = img;
    state.bgFlip = !state.bgFlip;
    var on = document.getElementById(state.bgFlip ? "bgA" : "bgB");
    var off = document.getElementById(state.bgFlip ? "bgB" : "bgA");
    on.style.backgroundImage = "url('" + img + "')";
    on.classList.add("show"); off.classList.remove("show");
    showCredit(img, state.bgFlip);
  }

  // ---------- photo credit + location ----------
  // Each background has a JSON sidecar with the same base name
  // (stormy-coast.png -> stormy-coast.json), like /bg/storm/coast.jpg + coast.json
  // on the microSD card. See docs/DESIGN-7IN-JC1060P470.md §6.3.
  var DEFAULT_CREDIT = "";   // used when a photo has no credit; "" = show no credit
  var creditCache = {};
  var PIN = '<svg class="pin" viewBox="0 0 12 16" aria-hidden="true"><path d="M6 0C2.7 0 0 2.6 0 5.9 0 10.3 6 16 6 16s6-5.7 6-10.1C12 2.6 9.3 0 6 0z" fill="rgba(255,255,255,0.82)"/><circle cx="6" cy="5.9" r="2.2" fill="rgba(0,0,0,0.55)"/></svg>';

  // ---------- galah photos as backgrounds ----------
  // serve.py proxies the configured galah frame at /api/photos (the token stays
  // on the server). Each photo carries "background": {location, credit, licence}.
  function galahPhoto() {
    var list = state.galahPhotos;
    return list.length ? list[state.galahIndex % list.length] : null;
  }
  function setGalahBackground() {
    var p = galahPhoto();
    if (!p) {   // galah not configured, unreachable with nothing cached, or empty frame: samples
      var scene = state.sceneMode === "auto" ? classify() : state.sceneMode;
      var img = SCENES[scene].img;
      if (state.shownBg === img) return;
      state.shownBg = img; state.bgFlip = !state.bgFlip;
      var on0 = document.getElementById(state.bgFlip ? "bgA" : "bgB"), off0 = document.getElementById(state.bgFlip ? "bgB" : "bgA");
      on0.style.backgroundImage = "url('" + img + "')";
      on0.classList.add("show"); off0.classList.remove("show");
      showCredit(img, state.bgFlip);
      return;
    }
    var key = "galah:" + p.id;
    if (state.shownBg === key) return;
    state.shownBg = key;
    state.bgFlip = !state.bgFlip;
    var on = document.getElementById(state.bgFlip ? "bgA" : "bgB");
    var off = document.getElementById(state.bgFlip ? "bgB" : "bgA");
    var url = "/galah/photo/" + encodeURIComponent(p.id) + ".jpg";
    var pre = new Image();
    pre.onload = function () {
      if (state.shownBg !== key) return;
      on.style.backgroundImage = "url('" + url + "')";
      on.classList.add("show"); off.classList.remove("show");
    };
    pre.src = url;
    var cap = document.getElementById(state.bgFlip ? "capA" : "capB");
    document.getElementById(state.bgFlip ? "capB" : "capA").classList.remove("show");
    cap.innerHTML = creditHtml(p.background || {});
    if (cap.innerHTML) cap.classList.add("show"); else cap.classList.remove("show");
    var next = state.galahPhotos[(state.galahIndex + 1) % state.galahPhotos.length];
    if (next && next !== p) { var n = new Image(); n.src = "/galah/photo/" + encodeURIComponent(next.id) + ".jpg"; }
  }
  function loadBackgroundChoice() {
    return fetch("/7in/backgrounds.json", { cache: "no-store" }).then(function (r) { return r.ok ? r.json() : null; })
      .catch(function () { return null; })
      .then(function (d) { if (d && (d.default === "galah" || d.default === "samples")) state.bgDefault = d.default; });
  }
  function loadGalahBackgrounds() {
    if (bgMode() !== "galah") return Promise.resolve();
    return fetch("/galah/photos.json", { cache: "no-store" }).then(function (r) { if (!r.ok) throw new Error("HTTP " + r.status); return r.json(); })
      .then(function (d) {
        state.galah = d;
        var current = galahPhoto();
        state.galahPhotos = d.source === "galah" && Array.isArray(d.photos) ? d.photos : [];
        if (current) {   // keep the photo on screen if it is still in the list
          var i = state.galahPhotos.findIndex(function (p) { return p.id === current.id; });
          state.galahIndex = i >= 0 ? i : 0;
        }
        if (d.source !== "galah") state.bgNote = "Backgrounds: " + (d.error || "galah is not configured; showing sample backgrounds");
        else if (!state.galahPhotos.length) state.bgNote = "Backgrounds: this galah frame has no photos; showing sample backgrounds";
        else state.bgNote = d.error ? "Backgrounds: " + d.error : null;
        state.shownBg = state.galahPhotos.length ? state.shownBg : null;
        render();
      })
      .catch(function (err) { state.bgNote = "Backgrounds: galah list did not load (" + err.message + ")"; render(); });
  }

  function sidecarUrl(img) { return img.replace(/\.[A-Za-z0-9]+$/, ".json"); }
  function str(v) { return typeof v === "string" ? v.trim() : ""; }

  // "📍 Location · © Credit (Licence)"; parts that are missing are left out.
  function creditHtml(meta) {
    meta = meta || {};
    var location = str(meta.location), credit = str(meta.credit) || DEFAULT_CREDIT, licence = str(meta.licence);
    if (!credit && !location) return "";
    var text = "";
    if (location) text += esc(location);
    if (credit) {
      var c = /^(©|\(c\)|copyright\b)/i.test(credit) ? credit : "© " + credit;
      text += (text ? " · " : "") + esc(c) + (licence ? " (" + esc(licence) + ")" : "");
    }
    return (location ? PIN : "") + '<span class="txt">' + text + "</span>";
  }
  function showCredit(img, flip) {
    var on = document.getElementById(flip ? "capA" : "capB");
    var off = document.getElementById(flip ? "capB" : "capA");
    off.classList.remove("show");
    function apply(meta) {
      if (state.shownBg !== img) return;   // a newer image took over
      on.innerHTML = creditHtml(meta);
      if (on.innerHTML) on.classList.add("show"); else on.classList.remove("show");
    }
    var key = sidecarUrl(img);
    if (key in creditCache) { apply(creditCache[key]); return; }
    on.classList.remove("show");
    fetch(key, { cache: "no-cache" }).then(function (r) { return r.ok ? r.json() : null; })
      .catch(function () { return null; })
      .then(function (meta) { creditCache[key] = meta; apply(meta); });
  }

  function placeName() {
    var loc = state.data && state.data.station && state.data.station.location;
    if (!loc) return { a: "Weather", b: "" };
    var parts = String(loc).split(",");
    return { a: parts[0].trim(), b: (parts[1] || "").trim() };
  }

  function renderHeader() {
    var p = nowParts(), place = placeName();
    document.getElementById("header").innerHTML =
      '<div class="place"><b>' + esc(place.a) + "</b><span>" + esc(place.b) + "</span></div>" +
      '<div class="tabs">' + VIEWS.map(function (v) { return '<div class="tab' + (v.id === state.view ? " on" : "") + '" data-view="' + v.id + '">' + esc(v.id === "pwr" ? "Baro · Wind" : v.label) + "</div>"; }).join("") + "</div>" +
      '<div class="clock"><span>' + DOW[p.dow] + " " + p.day + " " + MON[p.mon] + "</span><b>" + clock12(p.h, p.m) + "</b></div>";
  }

  function ageText() {
    var t = state.data && state.data.time && num(state.data.time.epoch);
    if (t === null || t === undefined) return { text: "no reading time", stale: true };
    var s = Math.max(0, Date.now() / 1000 - t);
    var text = s < 90 ? "just now" : s < 3600 ? Math.round(s / 60) + " min ago" : s < 172800 ? Math.round(s / 3600) + " h ago" : Math.round(s / 86400) + " days ago";
    return { text: text, stale: s > STALE_S };
  }

  function renderFooter() {
    var d = state.data || {}, age = ageText();
    var iso = d.time && d.time.iso, at = iso ? hhmmTo12(iso.substr(11, 5)) : "--";
    var fsrc = d.forecast && d.forecast.location && d.forecast.location.name;
    document.getElementById("footer").innerHTML =
      "<span>Updated " + at + ' · <span class="' + (age.stale ? "stale" : "") + '">' + age.text + "</span></span>" +
      "<span>" + (fsrc ? "Forecast: " + esc(fsrc) : "") + "</span>";
  }

  // ---------- pressure-trend outlook (mockup) ----------
  // Uses the 3-hour pressure change, current.barometerTrend3h (hPa), which the
  // WeeWX display.json.tmpl fills from $trend.barometer. Humidity change is
  // current.humidityTrend3h (percentage points over 3 h). Nothing sends that
  // field today, so "Storms possible" needs the panel to keep its own humidity
  // samples, the way it already keeps pressure samples for the sparkline.
  // Thresholds are in hPa per 3 hours:
  var OUTLOOK = { steady: 1.0, fastFall: 3.0, humidRise: 5 };
  var HUM_N = 6, HUM_MS = 30 * 60 * 1000;   // humidity kept every 30 min, last 3 h
  var humHist = [];
  function noteHumidity(d) {
    var h = d && d.current ? num(d.current.outHumidity) : null;
    var t = d && d.time ? num(d.time.epoch) : null;
    if (h === null) return;
    if (t === null) t = Date.now() / 1000;
    var last = humHist[humHist.length - 1];
    if (last && t <= last.t) return;
    if (!last || t - last.t >= HUM_MS / 1000) humHist.push({ t: t, h: h });
    while (humHist.length > HUM_N + 1) humHist.shift();
  }
  function humidityChange3h(c) {
    var given = num(c.humidityTrend3h);
    if (given !== null) return given;
    var now = num(c.outHumidity);
    if (now === null || !humHist.length) return null;
    var t0 = humHist[humHist.length - 1].t, old = null;
    for (var i = 0; i < humHist.length; i++) {
      if (t0 - humHist[i].t >= 2.5 * 3600) old = humHist[i];
    }
    return old ? now - old.h : null;   // needs about 3 h of samples
  }
  // Returns null when there is no 3 h trend yet.
  function outlook() {
    var c = (state.data && state.data.current) || {}, d = num(c.barometerTrend3h);
    if (d === null || c.barometerSimulated) return null;
    var dh = humidityChange3h(c), text, arrow, cls = "";
    if (d > OUTLOOK.steady) { text = "Improving"; arrow = "↑"; cls = "rise"; }
    else if (d >= -OUTLOOK.steady) { text = "Settled"; arrow = "→"; }
    else if (d > -OUTLOOK.fastFall) { text = "Change coming"; arrow = "↘"; cls = "fall"; }
    else if (dh !== null && dh >= OUTLOOK.humidRise) { text = "Storms possible"; arrow = "↓"; cls = "storm"; }
    else { text = "Rain or wind likely"; arrow = "↓"; cls = "fall"; }
    return { text: text, arrow: arrow, cls: cls, d: d, dh: dh };
  }

  // Icon version of the outlook: a strip of five forecast icons, as on home
  // weather station displays. The expected one is lit, the others are dim.
  var OUTLOOK_ICONS = [
    { key: "Improving", icon: "sun" },
    { key: "Settled", icon: "partly" },
    { key: "Change coming", icon: "cloud" },
    { key: "Rain or wind likely", icon: "rain" },
    { key: "Storms possible", icon: "storm" }
  ];
  function outlookStrip(o) {
    return '<div class="outlook icons ' + o.cls + '" role="img" aria-label="Next 12 h outlook: ' + esc(o.text) + '"><span class="lbl">Next 12 h</span>' +
      OUTLOOK_ICONS.map(function (it) {
        // When most of the next 12 h is after sunset / before sunrise, the sunny
        // and partly-cloudy icons use their night versions.
        var night = outlookMostlyNight(), ic = it.icon;
        if (night && ic === "sun") ic = "moon";
        if (night && ic === "partly") ic = "partlynight";
        return '<span class="fi' + (it.key === o.text ? " on" : "") + '">' + icon(ic, 60) + "</span>";
      }).join("") +
      '<span class="ta ' + o.cls + '">' + o.arrow + "</span></div>";
  }

  // Demo readings for ?outlook=<name>, one per outlook state. Placeholders only.
  var OUTLOOK_DEMOS = {
    settled:   { barometer: 1018.4, barometerTrend3h: 0.3,  outHumidity: 48, humidityTrend3h: -1, outTemp: 23.4, precis: "Partly cloudy" },
    improving: { barometer: 1022.1, barometerTrend3h: 2.2,  outHumidity: 41, humidityTrend3h: -6, outTemp: 21.8, precis: "Mostly sunny" },
    change:    { barometer: 1013.6, barometerTrend3h: -1.9, outHumidity: 58, humidityTrend3h: 3,  outTemp: 22.1, precis: "Cloudy" },
    rain:      { barometer: 1007.2, barometerTrend3h: -3.8, outHumidity: 71, humidityTrend3h: 2,  outTemp: 18.9, precis: "Cloudy" },
    storms:    { barometer: 1004.5, barometerTrend3h: -4.6, outHumidity: 84, humidityTrend3h: 12, outTemp: 24.2, precis: "Cloudy" }
  };
  function outlookDemoData(name) {
    var m = OUTLOOK_DEMOS[name], now = new Date();
    function p2(n) { return (n < 10 ? "0" : "") + n; }
    var off = -now.getTimezoneOffset(), iso = now.getFullYear() + "-" + p2(now.getMonth() + 1) + "-" + p2(now.getDate()) +
      "T" + p2(now.getHours()) + ":" + p2(now.getMinutes()) + ":00" + (off >= 0 ? "+" : "-") + p2(Math.floor(Math.abs(off) / 60)) + ":" + p2(Math.abs(off) % 60);
    return {
      source: "demo", error: null,
      station: { location: "Sample Town, SA" },
      time: { epoch: Math.floor(now.getTime() / 1000) - 120, iso: iso },
      units: { temp: "°C", pressure: "hPa", wind: "km/h", rain: "mm", rainRate: "mm/h" },
      current: { outTemp: m.outTemp, heatindex: m.outTemp, windchill: m.outTemp - 1.2, dewpoint: m.outTemp - 8,
        outHumidity: m.outHumidity, humidityTrend3h: m.humidityTrend3h, windSpeed: 12, windGust: 24, windDir: 250,
        barometer: m.barometer, barometerTrend3h: m.barometerTrend3h, rainToday: 0, rainRate: 0 },
      today: { outTempMax: Math.round(m.outTemp + 3), outTempMaxTime: "15:10", outTempMin: Math.round(m.outTemp - 9), outTempMinTime: "05:40",
        windGustMax: 31, windGustMaxTime: "13:20", rain: 0, rainRateMax: 0 },
      sun: { rise: "05:52", set: "20:26" },
      forecast: { location: { name: "Sample Town" }, days: [
        { precis: m.precis, min: Math.round(m.outTemp - 9), max: Math.round(m.outTemp + 3), rainChance: 20 },
        { precis: "Partly cloudy", min: 13, max: 25, rainChance: 10 } ] }
    };
  }

  function trend() {
    var o = outlook();
    if (!o) return { arrow: "", word: "", cls: "" };
    if (o.d > OUTLOOK.steady) return { arrow: "↑", word: "Rising", cls: "rise" };
    if (o.d < -OUTLOOK.steady) return { arrow: "↓", word: "Falling", cls: "fall" };
    return { arrow: "→", word: "Steady", cls: "" };
  }
  function pressureUnit() { var u = units().pressure || "hPa"; return u === "mbar" ? "hPa" : u; }

  function viewNow(scene) {
    var d = state.data || {}, c = d.current || {}, t = d.today || {};
    var temp = num(c.outTemp);
    var whole = temp === null ? "--" : String(Math.trunc(temp));
    var dec = temp === null ? "" : "." + Math.abs(Math.round(temp * 10) % 10);
    var feels = num(c.heatindex) !== null && num(c.outTemp) !== null && c.heatindex > c.outTemp + 0.5 ? c.heatindex : (num(c.windchill) !== null ? c.windchill : c.outTemp);
    var tr = trend(), ol = outlook();
    var days = forecastDays(), tomorrow = days[1];
    var sun = d.sun || {};
    var iconKind = scene === "night" ? "moon" : scene === "storm" ? "storm" : scene === "rain" ? "rain" : iconForPrecis((days[0] || {}).precis, false);
    return '<div class="now">' +
      '<div class="hero"><div class="top">' + icon(iconKind, 120) + '<div class="temp">' + whole + "<small>" + dec + "°</small></div></div>" +
      '<div class="cond">' + esc(conditionWord(scene)) + "</div>" +
      '<div class="feels">Feels like ' + f1(feels) + "° · Dew point " + f1(c.dewpoint) + "°</div></div>" +
      '<div class="side">' +
      '<div class="row"><span class="k">Humidity</span><span class="v">' + f0(c.outHumidity) + "<small>%</small></span></div>" +
      '<div class="row"><span class="k">Wind ' + compass(c.windDir) + '</span><span class="v">' + f0(c.windSpeed) + "<small>" + esc(units().wind || "km/h") + (num(c.windGust) !== null ? "<span class=\"gust\"> · gust " + f0(c.windGust) + "</span>" : "") + "</small></span></div>" +
      '<div class="row"><span class="k">Pressure</span><span class="v nowrap">' + f0(c.barometer) + "<small>" + esc(pressureUnit()) + "</small> " + '<small class="tarrow ' + (ol ? ol.cls : tr.cls) + '">' + (ol ? ol.arrow : tr.arrow) + "</small></span></div>" +
      '<div class="row"><span class="k">Rain today</span><span class="v">' + mm(rainMm(num(c.rainToday) !== null ? c.rainToday : t.rain)) + "<small>mm</small></span></div>" +
      "</div>" +
      (ol ? outlookStrip(ol) : "") +
      '<div class="band"><span>High <b>' + f0(t.outTempMax) + "°</b> " + hhmmTo12(t.outTempMaxTime) + "</span><span>Low <b>" + f0(t.outTempMin) + "°</b> " + hhmmTo12(t.outTempMinTime) + "</span>" +
      (tomorrow ? "<span>Tomorrow <b>" + esc(String(tomorrow.precis || "").replace(/\.$/, "")) + "</b> " + f0(tomorrow.min) + "–" + f0(tomorrow.max) + "°</span>" : "") +
      "<span>☀ " + hhmmTo12(sun.rise) + " – " + hhmmTo12(sun.set) + "</span></div>" +
      "</div>";
  }

  function cell(k, v, unit, detail) {
    return '<div class="cell"><div class="k">' + k + '</div><div class="v">' + v + (unit ? "<small>" + unit + "</small>" : "") + '</div><div class="d">' + (detail || "&nbsp;") + "</div></div>";
  }
  // Moon phase, as the firmware's moon.c: fraction of the synodic month since 2000-01-06.
  function moonPhase(ms) {
    var jd = ms / 86400000 + 2440587.5;
    var p = ((jd - 2451550.1) / 29.530588853) % 1;
    return p < 0 ? p + 1 : p;
  }
  var MOON_NAMES = ["New", "Waxing crescent", "First quarter", "Waxing gibbous", "Full", "Waning gibbous", "Last quarter", "Waning crescent"];
  function moonName(p) { return MOON_NAMES[Math.round(p * 8) % 8]; }
  function moonLit(p) { return Math.round((1 - Math.cos(p * 2 * Math.PI)) / 2 * 100); }
  // Moon window: dusk, night and dawn, from 15 min before sunset to 30 min after sunrise.
  function moonVisible() {
    var sun = (state.data && state.data.sun) || {};
    var np = nowParts(), t = np.h * 60 + np.m;
    var rise = minutesOf(sun.rise, 6 * 60), set = minutesOf(sun.set, 20 * 60);
    if (set <= rise) set = 20 * 60;
    return t < rise + 30 || t >= set - 15;
  }
  // Disc picture, southern sky (a waxing moon is bright on the left).
  function moonSvg(p, px) {
    var r = px / 2 - 1, c = px / 2, k = Math.cos(p * 2 * Math.PI);
    var pts = [], N = 48;
    for (var i = 0; i <= N; i++) { var y = -r + 2 * r * i / N; pts.push([Math.sqrt(Math.max(0, r * r - y * y)), y]); }
    var limb = pts.map(function (q, i) { return (i ? "L" : "M") + (c + q[0]).toFixed(2) + " " + (c + q[1]).toFixed(2); }).join(" ");
    var term = pts.slice().reverse().map(function (q) { return "L" + (c + k * q[0]).toFixed(2) + " " + (c + q[1]).toFixed(2); }).join(" ");
    var lit = '<path d="' + limb + " " + term + ' Z" fill="#F4F0DC"/>';
    var flip = p < 0.5 ? ' transform="translate(' + px + ' 0) scale(-1 1)"' : "";
    return '<svg class="moonpic" width="' + px + '" height="' + px + '" viewBox="0 0 ' + px + " " + px + '"><circle cx="' + c + '" cy="' + c + '" r="' + r + '" fill="#3A4656"/><g' + flip + ">" + lit + "</g></svg>";
  }
  function moonCell() {
    var p = state.moonDemo != null ? state.moonDemo : moonPhase(Date.now());
    return '<div class="cell moon">' + '<div class="k">Moon</div>' + moonSvg(p, 72) + '<div class="v">' + moonName(p) + '</div><div class="d">' + moonLit(p) + "% lit</div></div>";
  }
  function viewToday() {
    var d = state.data || {}, t = d.today || {}, sun = d.sun || {}, f = forecastDays()[0] || {};
    return '<div class="today">' +
      cell("High", f1(t.outTempMax) + "°", "", "at " + hhmmTo12(t.outTempMaxTime)) +
      cell("Low", f1(t.outTempMin) + "°", "", "at " + hhmmTo12(t.outTempMinTime)) +
      cell("Strongest gust", f0(t.windGustMax), esc(units().wind || "km/h"), compass(t.windGustMaxDir) + " at " + hhmmTo12(t.windGustMaxTime)) +
      cell("Rain since midnight", mm(rainMm(t.rain)), "mm", "max rate " + mm(rateMm(t.rainRateMax)) + " mm/h") +
      cell("Humidity", f0(t.outHumidityMin) + "–" + f0(t.outHumidityMax), "%", "lowest to highest") +
      (moonVisible() || state.moonDemo != null ? moonCell() : cell("Sun", hhmmTo12(sun.rise), "", "sets " + hhmmTo12(sun.set))) +
      "</div>";
  }
  function viewForecast() {
    var days = forecastDays().slice(0, 5), t = (state.data && state.data.today) || {};
    if (!days.length) return '<div class="empty">No forecast available.</div>';
    return '<div class="fc">' + days.map(function (day, i) {
      var name = i === 0 ? "Today" : (function () { var m = /^(\d{4})-(\d{2})-(\d{2})/.exec(day.date || ""); return m ? DOW[new Date(Date.UTC(+m[1], +m[2] - 1, +m[3])).getUTCDay()] : "Day " + (i + 1); })();
      var hi = num(day.max) !== null ? day.max : (i === 0 ? t.outTempMax : null);
      var lo = num(day.min) !== null ? day.min : (i === 0 ? t.outTempMin : null);
      var wet = num(day.rainChance) !== null && day.rainChance >= 30;
      return '<div class="day"><div class="n">' + name + "</div>" + icon(iconForPrecis(day.precis, i === 0 && isNight()), 120) +
        '<div class="hi">' + f0(hi) + '°</div><div class="lo">' + f0(lo) + "°</div>" +
        '<div class="p">' + esc(String(day.precis || "").replace(/\.$/, "")) + "</div>" +
        '<div class="r' + (wet ? " wet" : "") + '">' + (num(day.rainChance) !== null ? f0(day.rainChance) + "% rain" : "") + (day.rainRange ? "<br>" + esc(day.rainRange) : "") + "</div></div>";
    }).join("") + "</div>";
  }
  function compassRose(deg, size) {
    var s = size || 180, has = num(deg) !== null;
    var ticks = "";
    for (var a = 0; a < 360; a += 30) ticks += '<line x1="100" y1="14" x2="100" y2="' + (a % 90 ? 22 : 28) + '" stroke="rgba(255,255,255,.8)" stroke-width="' + (a % 90 ? 2 : 4) + '" transform="rotate(' + a + ' 100 100)"/>';
    // Arrow points to where the wind comes FROM (windDir), matching the text: a W wind points west.
    var arrow = has ? '<g transform="rotate(' + (deg % 360) + ' 100 100)"><path d="M100 40 L116 104 L100 94 L84 104 Z" fill="#FFD24A"/><line x1="100" y1="94" x2="100" y2="150" stroke="#FFD24A" stroke-width="6" stroke-linecap="round"/></g>' : "";
    return '<svg width="' + s + '" height="' + s + '" viewBox="0 0 200 200"><circle cx="100" cy="100" r="86" fill="rgba(0,0,0,.25)" stroke="rgba(255,255,255,.7)" stroke-width="3"/>' + ticks +
      '<text x="100" y="48" fill="#fff" font-size="20" font-weight="700" text-anchor="middle">N</text><text x="158" y="107" fill="#fff" font-size="16" text-anchor="middle">E</text><text x="100" y="168" fill="#fff" font-size="16" text-anchor="middle">S</text><text x="42" y="107" fill="#fff" font-size="16" text-anchor="middle">W</text>' + arrow + "</svg>";
  }
  function viewPwr() {
    var d = state.data || {}, c = d.current || {}, t = d.today || {}, tr = trend(), f = forecastDays()[0] || {};
    var t3 = num(c.barometerTrend3h);
    return '<div class="pwr">' +
      '<div class="col"><div class="h">Pressure</div><div class="big">' + f0(c.barometer) + "<small>" + esc(pressureUnit()) + "</small></div>" +
      '<div class="d ' + tr.cls + '">' + (tr.word ? tr.arrow + " " + tr.word : "No trend yet") + "</div>" +
      '<div class="d">' + (t3 !== null ? (t3 > 0 ? "+" : "") + t3.toFixed(1) + " in 3 hours" : "&nbsp;") + "</div></div>" +
      '<div class="col"><div class="h">Wind</div>' + compassRose(num(c.windDir), 170) +
      '<div class="big" style="font-size:46px">' + f0(c.windSpeed) + "<small>" + esc(units().wind || "km/h") + " " + compass(c.windDir) + "</small></div>" +
      '<div class="d">Gust ' + f0(c.windGust) + " · today's max " + f0(t.windGustMax) + " at " + hhmmTo12(t.windGustMaxTime) + "</div></div>" +
      '<div class="col"><div class="h">Rain</div><div class="big">' + mm(rainMm(num(c.rainToday) !== null ? c.rainToday : t.rain)) + "<small>mm today</small></div>" +
      '<div class="d">Now ' + mm(rateMm(c.rainRate)) + " mm/h · max " + mm(rateMm(t.rainRateMax)) + " mm/h</div>" +
      '<div class="d">' + (num(f.rainChance) !== null ? "Chance today " + f0(f.rainChance) + "%" + (f.rainRange ? " (" + esc(f.rainRange) + ")" : "") : "&nbsp;") + "</div></div>" +
      "</div>";
  }

  function render() {
    var scene = state.sceneMode === "auto" ? classify() : state.sceneMode;
    setBackground(scene);
    renderHeader();
    var v = document.getElementById("view");
    if (!state.data) v.innerHTML = '<div class="empty">' + esc(state.error || "Loading weather…") + "</div>";
    else v.innerHTML = state.view === "now" ? viewNow(scene) : state.view === "today" ? viewToday() : state.view === "forecast" ? viewForecast() : viewPwr();
    renderFooter();
    renderBar(scene);
  }

  // ---------- preview bar ----------
  function renderBar(scene) {
    var sb = document.getElementById("sceneButtons");
    sb.innerHTML = ["auto", "sunny", "cloudy", "rain", "storm", "night"].map(function (id) {
      var label = id === "auto" ? "Auto (" + SCENES[scene].label + ")" : SCENES[id].label;
      return '<button type="button" data-scene="' + id + '" class="' + (state.sceneMode === id ? "on" : "") + '">' + label + "</button>";
    }).join("");
    var vb = document.getElementById("viewButtons");
    vb.innerHTML = [{ id: "auto", label: "Auto-rotate" }].concat(VIEWS).map(function (v) {
      return '<button type="button" data-viewmode="' + v.id + '" class="' + (state.viewMode === v.id ? "on" : "") + '">' + v.label + "</button>";
    }).join("");
    var bb = document.getElementById("bgButtons");
    if (bb) bb.innerHTML = ["samples", "galah"].map(function (id) {
      return '<button type="button" data-bg="' + id + '" class="' + (bgMode() === id ? "on" : "") + '">' + (id === "galah" ? "galah photos" : "Sample scenes") + "</button>";
    }).join("");
    var st = document.getElementById("status"), d = state.data;
    if (state.error && !d) { st.textContent = state.error; st.className = "status stale"; return; }
    if (!d) return;
    var age = ageText();
    var bgText = "";
    if (bgMode() === "galah") {
      var gp = galahPhoto();
      bgText = gp ? " · backgrounds: galah (" + ((state.galahIndex % state.galahPhotos.length) + 1) + "/" + state.galahPhotos.length + ")" : " · backgrounds: samples";
      if (state.bgNote) bgText += " · " + state.bgNote.replace(/^Backgrounds: /, "");
    }
    st.textContent = "source: " + (d.source || "?") + " · reading " + age.text + (d.error ? " · " + d.error : "") + ((d.forecast && d.forecast.error) ? " · " + d.forecast.error : "") + bgText;
    st.className = "status" + (age.stale || d.error || (bgMode() === "galah" && state.bgNote) ? " stale" : "");
  }

  document.getElementById("bar").addEventListener("click", function (e) {
    var b = e.target.closest("button"); if (!b) return;
    if (b.dataset.scene) state.sceneMode = b.dataset.scene;
    if (b.dataset.viewmode) { state.viewMode = b.dataset.viewmode; if (state.viewMode !== "auto") state.view = state.viewMode; }
    if (b.id === "refresh") { load(); loadGalahBackgrounds(); }
    if (b.dataset.bg) {
      state.bgChoice = b.dataset.bg; state.shownBg = null; state.bgNote = null;
      loadGalahBackgrounds().then(render);
    }
    render();
  });
  function step(dir) {
    var i = VIEWS.findIndex(function (v) { return v.id === state.view; });
    state.view = VIEWS[(i + dir + VIEWS.length) % VIEWS.length].id;
    state.viewMode = state.view; render();
  }
  stage.addEventListener("click", function (e) {
    var tab = e.target.closest(".tab");
    if (tab) { state.view = tab.dataset.view; state.viewMode = state.view; render(); }
  });
  var downX = null;
  stage.addEventListener("pointerdown", function (e) { downX = e.clientX; });
  stage.addEventListener("pointerup", function (e) { if (downX === null) return; var dx = e.clientX - downX; downX = null; if (Math.abs(dx) > 50) step(dx < 0 ? 1 : -1); });
  document.addEventListener("keydown", function (e) { if (e.key === "ArrowRight") step(1); if (e.key === "ArrowLeft") step(-1); });

  setInterval(function () {
    if (state.viewMode !== "auto") return;
    var i = VIEWS.findIndex(function (v) { return v.id === state.view; });
    state.view = VIEWS[(i + 1) % VIEWS.length].id; render();
  }, ROTATE_MS);
  setInterval(function () { renderHeader(); renderFooter(); }, 15000);

  // ---------- scale the 1024x600 stage to the window ----------
  function fit() {
    var avail = Math.min(window.innerWidth - 60, (window.innerHeight - document.getElementById("bar").offsetHeight - 110) * W / H);
    var s = Math.max(0.3, Math.min(1.5, avail / W));
    stage.style.transform = "scale(" + s + ")";
    var wrap = document.getElementById("wrap");
    wrap.style.height = (H * s + 30) + "px";
    stage.style.marginRight = (W * s - W) + "px";
  }
  window.addEventListener("resize", fit);

  function load() {
    if (state.outlookDemo) { state.data = outlookDemoData(state.outlookDemo); state.error = null; render(); return; }
    fetch("/api/weather", { cache: "no-store" }).then(function (r) {
      if (!r.ok) throw new Error("HTTP " + r.status); return r.json();
    }).then(function (d) { state.data = d; state.error = null; noteHumidity(d); render(); })
      .catch(function (err) { state.error = "Weather did not load (" + err.message + ")"; render(); });
  }
  fit(); render(); load();
  loadBackgroundChoice().then(function () { render(); return loadGalahBackgrounds(); });
  setInterval(load, POLL_MS);
  setInterval(loadGalahBackgrounds, 3 * 60000);
  setInterval(function () {
    if (bgMode() !== "galah" || state.galahPhotos.length < 2) return;
    state.galahIndex = (state.galahIndex + 1) % state.galahPhotos.length;
    render();
  }, GALAH_BG_MS);
})();

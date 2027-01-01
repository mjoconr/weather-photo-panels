// Weather indoor console, laid out at the panel's native 480×272.
// Auto-rotation is Now, Today, and Pressure. Wind and Rain join only
// while those conditions are actually happening. Touch can open any page.

const ROTATE_MS = 8000;
const POLL_MS = 60000;
const HOLD_MS = 20000;
const GUST_STRONG_KMH = 40;
const WIND_STRONG_KMH = 30;
const RAIN_CM = 0.01;

const DIRS = ["N", "NNE", "NE", "ENE", "E", "ESE", "SE", "SSE", "S", "SSW", "SW", "WSW", "W", "WNW", "NW", "NNW"];
const PAGES = [
  ["now", "Now"],
  ["today", "Today"],
  ["forecast", "Forecast"],
  ["pressure", "Pressure"],
  ["wind", "Wind"],
  ["rain", "Rain"],
];

const state = {
  raw: null,
  scene: new URLSearchParams(location.search).get("scene") || "live",
  page: "now",
  // ?sensor=1 previews the panel's own indoor sensor (firmware bme280.c):
  // its reading replaces the station's Inside values and is labelled "sensor".
  indoorSensor: new URLSearchParams(location.search).get("sensor") === "1",
  holdUntil: 0,
  shownAt: performance.now(),
};

const $ = (id) => document.getElementById(id);

function el(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text != null) node.textContent = text;
  return node;
}

function num(value, digits) {
  if (value == null || Number.isNaN(Number(value))) return "—";
  return Number(value).toFixed(digits);
}

function toKmh(value, unit) {
  const scale = { "km/h": 1, kph: 1, mph: 1.60934, "m/s": 3.6, kt: 1.852, knots: 1.852 };
  const factor = scale[unit];
  if (value == null || factor == null) return null;
  return value * factor;
}

function toCm(value, unit) {
  const scale = { cm: 1, mm: 0.1, in: 2.54 };
  const factor = scale[unit];
  if (value == null || factor == null) return null;
  return value * factor;
}

function toCmh(value, unit) {
  const scale = { "cm/h": 1, "cm/hr": 1, "mm/h": 0.1, "mm/hr": 0.1, "in/h": 2.54, "in/hr": 2.54 };
  const factor = scale[unit];
  if (value == null || factor == null) return null;
  return value * factor;
}

function compass(deg) {
  if (deg == null || Number.isNaN(Number(deg))) return null;
  const wrapped = ((Number(deg) % 360) + 360) % 360;
  return DIRS[Math.round(wrapped / 22.5) % 16];
}

function tempClass(value, unit) {
  if (value == null) return "";
  const c = unit && unit.includes("F") ? (value - 32) * 5 / 9 : value;
  if (c >= 35) return "hot";
  if (c >= 28) return "warm";
  if (c < 10) return "cold";
  return "";
}

function clockString(date) {
  return date.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
}

function shortWhen(text) {
  if (!text) return "";
  const match = String(text).match(/(\d{1,2}):(\d{2})(?::\d{2})?\s*([AaPp][Mm])?/);
  if (!match) return String(text);
  let hour = Number(match[1]);
  const minute = match[2];
  const ampm = match[3];
  if (ampm) {
    const up = ampm.toUpperCase();
    if (up === "PM" && hour < 12) hour += 12;
    if (up === "AM" && hour === 12) hour = 0;
  }
  const suffix = hour >= 12 ? "pm" : "am";
  const hour12 = hour % 12 || 12;
  return `${hour12}:${minute} ${suffix}`;
}

function trendOf(delta, unit) {
  if (delta == null || Number.isNaN(Number(delta))) return { word: "steady", arrow: "→" };
  let hpa = Number(delta);
  if (unit === "inHg") hpa *= 33.8639;
  if (Math.abs(hpa) < 0.7) return { word: "steady", arrow: "→" };
  if (hpa >= 2.5) return { word: "rising fast", arrow: "↑" };
  if (hpa > 0) return { word: "rising", arrow: "↗" };
  if (hpa <= -2.5) return { word: "falling fast", arrow: "↓" };
  return { word: "falling", arrow: "↘" };
}

function withRoomSensors(data) {
  const next = structuredClone(data);
  const current = next.current || (next.current = {});
  const fahrenheit = (next.units.temp || "").includes("F");
  const inches = (next.units.pressure || "") === "inHg";
  if (current.inTemp == null) {
    current.inTemp = fahrenheit ? 72 : 22.4;
    current.inTempSimulated = true;
  }
  if (current.inHumidity == null) {
    current.inHumidity = 46;
    current.inHumiditySimulated = true;
  }
  if (current.barometer == null) {
    current.barometer = inches ? 30.02 : 1016.4;
    current.barometerSimulated = true;
    if (!next.units.pressure || next.units.pressure === "hPa") next.units.pressure = inches ? "inHg" : "hPa";
  }
  return next;
}

function applyScene(data) {
  if (!data || state.scene === "live") return data;
  const next = structuredClone(data);
  const current = next.current;
  const today = next.today;
  if (state.scene === "wind") {
    current.windSpeed = 36;
    current.windGust = 54;
    current.windDir = 210;
    today.windGustMax = 54;
    today.windGustMaxDir = 210;
    today.windGustMaxTime = "17:40";
  } else if (state.scene === "rain") {
    current.rainRate = 0.42;
    current.rainToday = 0.86;
    today.rain = 0.86;
    today.rainRateMax = 1.2;
  } else if (state.scene === "hot") {
    current.outTemp = 41.2;
    current.heatindex = 44.6;
    current.dewpoint = 14;
    today.outTempMax = 42.8;
    today.outTempMaxTime = "15:50";
  }
  return next;
}

function withIndoorSensor(data) {
  if (!state.indoorSensor || !data || data.error) return data;
  const next = structuredClone(data);
  const current = next.current || (next.current = {});
  const fahrenheit = ((next.units && next.units.temp) || "").includes("F");
  current.inTemp = fahrenheit ? 26.4 * 9 / 5 + 32 : 26.4;
  current.inHumidity = 41;
  current.inTempSimulated = false;
  current.inHumiditySimulated = false;
  current.indoorSensor = true;
  return next;
}

function view() {
  if (!state.raw) return null;
  return withIndoorSensor(applyScene(withRoomSensors(state.raw)));
}

function windActive(data) {
  const unit = data.units.wind;
  const gust = toKmh(data.current.windGust, unit);
  const speed = toKmh(data.current.windSpeed, unit);
  const day = toKmh(data.today.windGustMax, unit);
  return (gust != null && gust >= GUST_STRONG_KMH)
    || (speed != null && speed >= WIND_STRONG_KMH)
    || (day != null && day >= GUST_STRONG_KMH);
}

function rainActive(data) {
  const rate = toCmh(data.current.rainRate, data.units.rainRate);
  const today = toCm(data.current.rainToday ?? data.today.rain, data.units.rain);
  return (rate != null && rate > 0) || (today != null && today >= RAIN_CM);
}

function forecastDays(data) {
  return data && data.forecast && Array.isArray(data.forecast.days) ? data.forecast.days : [];
}

function weekdayLabel(date, index) {
  if (index === 0) return "Today";
  if (!date) return "—";
  const parsed = new Date(`${date}T12:00:00Z`);
  if (Number.isNaN(parsed.getTime())) return date;
  return parsed.toLocaleDateString([], { weekday: "short", timeZone: "UTC" });
}

function autoPages(data) {
  return PAGES.map(([id]) => id).filter((id) => {
    if (id === "forecast") return forecastDays(data).length > 0;
    if (id === "wind") return windActive(data);
    if (id === "rain") return rainActive(data);
    return true;
  });
}

function feels(current) {
  const temp = current.outTemp;
  if (temp == null) return null;
  if (current.heatindex != null && current.heatindex - temp >= 1) {
    return { label: "heat", value: current.heatindex };
  }
  if (current.windchill != null && temp - current.windchill >= 1) {
    return { label: "chill", value: current.windchill };
  }
  return null;
}

function card(label, valueNode, sub, extraClass, onClick) {
  const node = el(onClick ? "button" : "div", `card${extraClass ? " " + extraClass : ""}`);
  if (onClick) {
    node.type = "button";
    node.addEventListener("click", (event) => {
      event.stopPropagation();
      onClick();
    });
  }
  const head = el("div", "k");
  head.append(el("span", null, label));
  node.append(head, valueNode, el("div", "sub", sub));
  return node;
}

function tempNode(value, unit) {
  const node = el("div", `temp ${tempClass(value, unit)}`);
  node.append(document.createTextNode(num(value, 1)));
  node.append(el("span", null, "°"));
  return node;
}

function renderNow(data) {
  const root = el("div", "now");
  const temps = el("div", "temps");
  const current = data.current;
  const unit = data.units.temp;
  const feel = feels(current);
  const outdoorSub = [
    current.outHumidity != null ? `${num(current.outHumidity, 0)}%` : null,
    current.dewpoint != null ? `dew ${num(current.dewpoint, 1)}°` : null,
    feel ? `${feel.label} ${num(feel.value, 1)}°` : null,
  ].filter(Boolean).join("  ");
  const indoorBits = [];
  if (current.inHumidity != null) indoorBits.push(`${num(current.inHumidity, 0)}%`);
  if (current.indoorSensor) indoorBits.push("sensor");
  else if (current.inTempSimulated) indoorBits.push("simulated");
  temps.append(
    card("Outside", tempNode(current.outTemp, unit), outdoorSub, tempClass(current.outTemp, unit)),
    card("Inside", tempNode(current.inTemp, unit), indoorBits.join("  "), current.inTempSimulated ? "" : ""),
  );

  const metrics = el("div", "metrics");
  const pressureUnit = data.units.pressure || "hPa";
  const pressureDigits = pressureUnit === "inHg" ? 2 : 1;
  const trend = current.barometerSimulated
    ? { word: `${pressureUnit} · simulated`, arrow: "" }
    : trendOf(current.barometerTrend3h, pressureUnit);
  const windUnit = data.units.wind || "";
  const calm = current.windSpeed === 0 || current.windSpeed == null;
  const windMain = calm ? "Calm" : num(current.windSpeed, 0);
  const windPoint = compass(current.windDir);
  let windSub = calm ? "no wind" : (windPoint ? `${windPoint} ${windUnit}` : windUnit);
  if (current.windGust > 0) windSub = `gust ${num(current.windGust, 0)} ${windSub}`;
  else if (data.today.windGustMax > 0) {
    const gustPoint = compass(data.today.windGustMaxDir);
    windSub = `max ${num(data.today.windGustMax, 0)}${gustPoint ? " " + gustPoint : ""}`;
  }
  const rainUnit = data.units.rain || "";
  const rain = current.rainToday ?? data.today.rain;
  const rateUnit = data.units.rainRate || "";
  metrics.append(
    card(
      "Pressure",
      el("div", "metric", `${num(current.barometer, pressureDigits)}`),
      `${trend.arrow ? trend.arrow + " " : ""}${trend.word}`.trim(),
      "",
      () => show("pressure"),
    ),
    card(
      "Wind",
      el("div", "metric", windMain),
      windSub,
      windActive(data) ? "windy" : "",
      () => show("wind"),
    ),
    card(
      "Rain",
      el("div", "metric", num(rain, 2)),
      rainActive(data) ? `rate ${num(current.rainRate, 2)} ${rateUnit}` : `${rainUnit} today`,
      rainActive(data) ? "wet" : "",
      () => show("rain"),
    ),
  );
  root.append(temps, metrics);
  return root;
}

function line(name, value, extra) {
  const row = el("div", "line");
  row.append(el("div", "name", name), el("div", "value", value), el("div", "extra", extra || ""));
  return row;
}

function renderToday(data) {
  const root = el("div", "sheet");
  const windUnit = data.units.wind || "";
  const rainUnit = data.units.rain || "";
  const gustPoint = compass(data.today.windGustMaxDir);
  root.append(
    line("High", `${num(data.today.outTempMax, 1)}°`, shortWhen(data.today.outTempMaxTime)),
    line("Low", `${num(data.today.outTempMin, 1)}°`, shortWhen(data.today.outTempMinTime)),
    line("Gust", `${num(data.today.windGustMax, 0)} ${windUnit}`, [gustPoint, shortWhen(data.today.windGustMaxTime)].filter(Boolean).join("  ")),
    line("Rain", `${num(data.today.rain, 2)} ${rainUnit}`, data.today.rainRateMax != null ? `peak ${num(data.today.rainRateMax, 2)}` : ""),
    line("Humidity", data.today.outHumidityMin != null ? `${num(data.today.outHumidityMin, 0)}–${num(data.today.outHumidityMax, 0)}%` : "—", "outside"),
  );
  return root;
}

function renderForecast(data) {
  const root = el("div", "forecast");
  const source = data.forecast || {};
  const days = forecastDays(data).slice(0, 5);
  const place = (source.location && source.location.name) || "BOM";
  const head = el("div", "forecast-head");
  head.append(el("span", null, "Forecast"), el("span", "forecast-place", `${place} · BOM`));
  root.append(head);
  if (!days.length) {
    root.append(el("div", "empty", "No forecast available."));
    return root;
  }

  const list = el("div", "forecast-list");
  days.forEach((day, index) => {
    const chance = day.rainChance == null ? null : Number(day.rainChance);
    const wet = chance != null && chance >= 30;
    const row = el("div", `forecast-row${index === 0 ? " today" : ""}${wet ? " wet" : ""}`);
    row.append(el("div", "forecast-day", weekdayLabel(day.date, index)));
    row.append(el("div", "forecast-text", day.precis || "—"));

    const min = day.min == null ? "—" : num(day.min, 0);
    const max = day.max == null ? "—" : num(day.max, 0);
    row.append(el("div", "forecast-temp", `${min}° / ${max}°`));

    let rain = chance == null ? "—" : `${num(chance, 0)}%`;
    if (day.rainRange) rain += ` · ${day.rainRange}`;
    row.append(el("div", "forecast-rain", rain));
    list.append(row);
  });
  root.append(list);
  return root;
}

function renderPressure(data) {
  const root = el("div", "sheet");
  const unit = data.units.pressure || "hPa";
  const digits = unit === "inHg" ? 2 : 1;
  const trend = data.current.barometerSimulated
    ? { word: "No station pressure yet", arrow: "" }
    : trendOf(data.current.barometerTrend3h, unit);
  const hero = el("div", "hero");
  const big = el("div", "big");
  big.append(document.createTextNode(num(data.current.barometer, digits)));
  big.append(el("span", null, unit === "inHg" ? " in" : ` ${unit || "hPa"}`));
  const aside = el("div", "aside");
  aside.append(el("strong", null, trend.word));
  if (!data.current.barometerSimulated && data.current.barometerTrend3h != null) {
    const sign = data.current.barometerTrend3h > 0 ? "+" : "";
    aside.append(document.createTextNode(`${sign}${num(data.current.barometerTrend3h, digits)} over 3 h`));
  } else {
    aside.append(document.createTextNode("Indoor sensor will replace this"));
  }
  hero.append(big, aside);
  root.append(hero);
  root.append(line("Inside", `${num(data.current.inTemp, 1)}°`, data.current.indoorSensor ? "sensor" : data.current.inTempSimulated ? "simulated" : "from station"));
  root.append(line("Humidity", data.current.inHumidity != null ? `${num(data.current.inHumidity, 0)}%` : "—", "inside"));
  if (data.sun && (data.sun.rise || data.sun.set)) {
    root.append(line("Sun", `${data.sun.rise || "—"}`, `sets ${data.sun.set || "—"}`));
  }
  return root;
}

function renderWind(data) {
  const root = el("div", "sheet");
  const unit = data.units.wind || "";
  const point = compass(data.current.windDir);
  const hero = el("div", "hero");
  const big = el("div", `big ${windActive(data) ? "warm" : ""}`);
  const calm = data.current.windSpeed === 0 || data.current.windSpeed == null;
  big.append(document.createTextNode(calm ? "Calm" : num(data.current.windSpeed, 0)));
  if (!calm) big.append(el("span", null, ` ${unit}`));
  const aside = el("div", "aside");
  aside.append(el("strong", null, point || (calm ? "—" : "")));
  aside.append(document.createTextNode(data.current.windDir != null ? `${num(data.current.windDir, 0)}°` : "direction unavailable"));
  hero.append(big, aside);
  root.append(hero);
  const gustPoint = compass(data.today.windGustMaxDir);
  root.append(line("Gust", data.current.windGust != null ? `${num(data.current.windGust, 0)} ${unit}` : "—", "right now"));
  root.append(line("Today", data.today.windGustMax != null ? `${num(data.today.windGustMax, 0)} ${unit}` : "—", [gustPoint, shortWhen(data.today.windGustMaxTime)].filter(Boolean).join("  ")));
  root.append(line("Status", windActive(data) ? "On rotation" : "Quiet", windActive(data) ? "strong enough to keep this page" : "opens from the wind tile"));
  return root;
}

function renderRain(data) {
  const root = el("div", "sheet");
  const hero = el("div", "hero");
  const big = el("div", `big ${rainActive(data) ? "cold" : ""}`);
  const amount = data.current.rainToday ?? data.today.rain;
  big.append(document.createTextNode(num(amount, 2)));
  big.append(el("span", null, ` ${data.units.rain || ""}`));
  const aside = el("div", "aside");
  aside.append(el("strong", null, "today"));
  aside.append(document.createTextNode(`rate ${num(data.current.rainRate, 2)} ${data.units.rainRate || ""}`));
  hero.append(big, aside);
  root.append(hero);
  root.append(line("Peak", data.today.rainRateMax != null ? `${num(data.today.rainRateMax, 2)} ${data.units.rainRate || ""}` : "—", "since midnight"));
  root.append(line("Status", rainActive(data) ? "On rotation" : "Dry", rainActive(data) ? "rain today or rain falling" : "opens from the rain tile"));
  return root;
}

const RENDER = {
  now: renderNow,
  today: renderToday,
  forecast: renderForecast,
  pressure: renderPressure,
  wind: renderWind,
  rain: renderRain,
};

function show(page) {
  state.page = page;
  state.shownAt = performance.now();
  state.holdUntil = performance.now() + HOLD_MS;
  paint();
}

function paint() {
  const data = view();
  const page = $("page");
  page.replaceChildren();
  if (!data) {
    page.append(el("div", "empty", "Waiting for the station…"));
    return;
  }
  if (data.error && data.current.outTemp == null) {
    page.append(el("div", "empty", data.error));
  } else {
    page.append(RENDER[state.page](data));
  }

  const place = data.station.location ? data.station.location.split(",")[0] : "Station";
  $("place").textContent = place;
  const flags = $("flags");
  flags.replaceChildren();
  if (windActive(data)) flags.append(el("span", "flag", "WIND"));
  if (rainActive(data)) flags.append(el("span", "flag rain", "RAIN"));
  if (data.current.barometerSimulated || data.current.inTempSimulated) flags.append(el("span", "flag sim", "IN SIM"));

  const dots = $("dots");
  dots.replaceChildren();
  for (const id of autoPages(data)) {
    const [pageId, label] = PAGES.find(([name]) => name === id);
    const dot = el("button", `dot${id === state.page ? " on" : ""}${id === "wind" || id === "rain" ? " alert" : ""}`);
    dot.type = "button";
    dot.setAttribute("aria-label", label);
    dot.addEventListener("click", () => show(pageId));
    dots.append(dot);
  }
  const currentName = PAGES.find(([id]) => id === state.page);
  $("page-name").textContent = currentName ? currentName[1] : "";

  const epoch = data.time && data.time.epoch;
  const age = $("age");
  if (!epoch) {
    age.textContent = data.source || "";
    age.classList.remove("stale");
  } else {
    const minutes = Math.max(0, Math.round((Date.now() / 1000 - epoch) / 60));
    age.textContent = minutes < 1 ? "just now" : `${minutes}m ago`;
    age.classList.toggle("stale", minutes > 20);
  }
  const source = $("source");
  const via = data.source === "display.json" ? "display.json" : data.source === "rss" ? "rss.xml" : (data.source || "");
  source.textContent = state.scene === "live" ? via : `${via} · ${state.scene} preview`;
}

function step(delta) {
  const data = view();
  if (!data) return;
  const order = PAGES.map(([id]) => id);
  let index = order.indexOf(state.page);
  if (index < 0) index = 0;
  index = (index + delta + order.length) % order.length;
  show(order[index]);
}

function tickClock() {
  $("clock").textContent = clockString(new Date());
}

function tickRotate() {
  const data = view();
  const bar = $("progress");
  if (!data || performance.now() < state.holdUntil) {
    bar.style.width = "0";
    return;
  }
  const pages = autoPages(data);
  if (!pages.length) return;
  const elapsed = performance.now() - state.shownAt;
  bar.style.width = `${Math.min(100, (elapsed / ROTATE_MS) * 100)}%`;
  if (elapsed < ROTATE_MS) return;
  const index = pages.indexOf(state.page);
  const next = pages[(index + 1 + pages.length) % pages.length];
  state.page = next;
  state.shownAt = performance.now();
  paint();
}

async function poll() {
  try {
    const response = await fetch("/api/conditions", { cache: "no-store" });
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    state.raw = await response.json();
    paint();
  } catch (error) {
    state.raw = {
      schema: 1,
      source: "none",
      error: "This Mac could not read the station. Leave serve.py running.",
      station: {},
      time: {},
      units: {},
      current: {},
      today: {},
      sun: {},
    };
    paint();
  }
}

function fit() {
  const scale = Math.min((window.innerWidth - 24) / 520, (window.innerHeight - 120) / 312);
  const safe = Math.max(0.6, Math.min(scale, 2.4));
  $("viewport").style.transform = `scale(${safe})`;
  $("stage").style.width = `${520 * safe}px`;
  $("stage").style.height = `${312 * safe}px`;
}

let pointer = null;
$("lcd").addEventListener("pointerdown", (event) => {
  pointer = { x: event.clientX, y: event.clientY };
});
$("lcd").addEventListener("pointerup", (event) => {
  if (!pointer) return;
  const dx = event.clientX - pointer.x;
  pointer = null;
  if (Math.abs(dx) < 40) return;
  step(dx < 0 ? 1 : -1);
});

document.addEventListener("keydown", (event) => {
  if (event.key === "ArrowRight") step(1);
  if (event.key === "ArrowLeft") step(-1);
});

for (const button of document.querySelectorAll("#controls button")) {
  button.addEventListener("click", () => {
    state.scene = button.dataset.scene;
    for (const other of document.querySelectorAll("#controls button")) other.classList.toggle("on", other === button);
    if (state.scene === "wind") state.page = "wind";
    if (state.scene === "rain") state.page = "rain";
    if (state.scene === "hot") state.page = "now";
    if (state.scene === "live") state.page = "now";
    state.shownAt = performance.now();
    state.holdUntil = performance.now() + HOLD_MS;
    paint();
  });
}

if (state.scene === "wind") state.page = "wind";
if (state.scene === "rain") state.page = "rain";
const requestedPage = new URLSearchParams(location.search).get("page");
if (PAGES.some(([id]) => id === requestedPage)) state.page = requestedPage;
for (const button of document.querySelectorAll("#controls button")) {
  button.classList.toggle("on", button.dataset.scene === state.scene);
}

fit();
window.addEventListener("resize", fit);
paint();
tickClock();
setInterval(tickClock, 1000);
setInterval(tickRotate, 200);
poll();
setInterval(poll, POLL_MS);

// pantau status page. Plain JS, no build step. All server-provided text is
// written with textContent, never innerHTML.
"use strict";

const $ = (sel) => document.querySelector(sel);
const monitorsEl = $("#monitors");
const tpl = $("#monitor-tpl");
const cards = new Map(); // monitor id -> card element
let monitorNames = new Map();
let states = new Map(); // monitor id -> state

const pct = (r) => (r == null ? "–" : (r * 100).toFixed(r >= 0.99995 ? 0 : 2) + "%");
const ms = (ns) => Math.round(ns / 1e6) + " ms";

function renderMonitor(m) {
  let card = cards.get(m.id);
  if (!card) {
    card = tpl.content.firstElementChild.cloneNode(true);
    cards.set(m.id, card);
    monitorsEl.appendChild(card);
  }
  card.querySelector(".name").textContent = m.name;
  card.querySelector(".uptime").textContent = pct(m.uptime["30d"]) + " · 30d";
  card.querySelector(".uptime").title =
    `24h ${pct(m.uptime["24h"])} · 7d ${pct(m.uptime["7d"])} · 30d ${pct(m.uptime["30d"])}`;

  const bars = card.querySelector(".bars");
  bars.replaceChildren(
    ...m.days.map((d) => {
      const b = document.createElement("span");
      b.className = "bar";
      if (d.checks > 0) {
        const warn = d.uptime < 0.99 || d.degraded > 0;
        b.classList.add(d.uptime < 0.95 ? "bad" : warn ? "warn" : "good");
      } else if (d.maintenance > 0) {
        b.classList.add("maint"); // the whole day was planned maintenance
      }
      const extra = [];
      if (d.degraded > 0) extra.push(`${d.degraded} degraded`);
      if (d.maintenance > 0) extra.push(`${d.maintenance} during maintenance`);
      b.title =
        d.checks === 0 && d.maintenance === 0
          ? `${d.date}: no data`
          : `${d.date}: ${d.checks > 0 ? pct(d.uptime) : "maintenance"} (${d.checks} checks` +
            (extra.length ? `, ${extra.join(", ")})` : ")");
      return b;
    })
  );
  bars.setAttribute("aria-label", `${m.name}: daily uptime for the last ${m.days.length} days`);
  renderLive(m);
}

// renderLive updates the fields that change with every check.
function renderLive(m) {
  const card = cards.get(m.id);
  if (!card) return;
  const state = card.querySelector(".state");
  state.className = "state " + m.state;
  state.title = m.state;
  const latency = card.querySelector(".latency");
  if (m.state === "maintenance") {
    latency.textContent = `Maintenance: ${m.maintenance}`;
    latency.title = m.last ? `Last check: ${m.last.message}` : "";
  } else if (m.last) {
    latency.textContent = `${ms(m.last.latency)} · ${m.last.message}`;
    latency.title = "Last check " + new Date(m.last.checked_at).toLocaleString();
  }
  states.set(m.id, m.state);
  renderBanner();
}

function renderBanner() {
  const all = [...states.values()];
  const named = (state) => [...states].filter(([, s]) => s === state).map(([id]) => monitorNames.get(id) || id);
  const down = named("down");
  const degraded = named("degraded");
  const banner = $("#banner");
  const text = $("#banner-text");
  if (down.length > 0) {
    banner.className = "banner banner-down";
    text.textContent = down.length === 1 ? `${down[0]} is down` : `${down.length} services are down`;
  } else if (degraded.length > 0) {
    banner.className = "banner banner-degraded";
    text.textContent =
      degraded.length === 1 ? `${degraded[0]} is degraded` : `${degraded.length} services are degraded`;
  } else if (all.includes("maintenance") && all.every((s) => s === "up" || s === "maintenance")) {
    banner.className = "banner banner-maintenance";
    text.textContent = "Scheduled maintenance in progress";
  } else if (all.length > 0 && all.every((s) => s === "up")) {
    banner.className = "banner banner-up";
    text.textContent = "All systems operational";
  } else {
    banner.className = "banner banner-unknown";
    text.textContent = "Checking services…";
  }
}

async function loadStatus() {
  const res = await fetch("/api/status");
  if (!res.ok) throw new Error("status " + res.status);
  const data = await res.json();
  document.title = data.title;
  $("#title").textContent = data.title;
  $("#version").textContent = data.version;
  monitorNames = new Map(data.monitors.map((m) => [m.id, m.name]));
  data.monitors.forEach(renderMonitor);
  renderMaintenance(data.maintenance || []);
}

const fmtTime = (d) =>
  d.toLocaleString(undefined, { weekday: "short", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });

// fmtDuration renders milliseconds as "45 min", "2 h" or "1 h 30 min".
function fmtDuration(msecs) {
  const mins = Math.max(1, Math.round(msecs / 60000));
  if (mins < 60) return `${mins} min`;
  const h = Math.floor(mins / 60);
  const m = mins % 60;
  return m === 0 ? `${h} h` : `${h} h ${m} min`;
}

function renderMaintenance(list) {
  const section = $("#maintenance-section");
  section.hidden = list.length === 0;
  const now = new Date();
  $("#maintenance").replaceChildren(
    ...list.map((w) => {
      const li = document.createElement("li");
      const start = new Date(w.start);
      const end = new Date(w.end);
      const name = document.createElement("div");
      name.className = "name";
      name.textContent = w.name;
      const when = document.createElement("div");
      when.className = "when";
      if (start <= now && now < end) {
        const active = document.createElement("span");
        active.className = "active";
        active.textContent = "In progress";
        when.append(active, ` · until ${fmtTime(end)}`);
      } else {
        when.textContent = `${fmtTime(start)} – ${fmtTime(end)}`;
      }
      const scope = document.createElement("div");
      scope.className = "scope";
      scope.textContent =
        w.monitors && w.monitors.length > 0
          ? "Affects: " + w.monitors.map((id) => monitorNames.get(id) || id).join(", ")
          : "Affects: all services";
      li.append(name, when, scope);
      return li;
    })
  );
}

async function loadIncidents() {
  const res = await fetch("/api/incidents?limit=10");
  if (!res.ok) return;
  const list = await res.json();
  const el = $("#incidents");
  if (list.length === 0) {
    const li = document.createElement("li");
    li.className = "empty";
    li.textContent = "No incidents recorded.";
    el.replaceChildren(li);
    return;
  }
  el.replaceChildren(
    ...list.map((inc) => {
      const li = document.createElement("li");
      const title = document.createElement("div");
      title.textContent = monitorNames.get(inc.monitor) || inc.monitor;
      title.style.fontWeight = "600";
      const sev = document.createElement("span");
      sev.className = "severity " + (inc.severity === "degraded" ? "degraded" : "down");
      sev.textContent = inc.severity === "degraded" ? "Degraded" : "Outage";
      title.append(sev);
      const cause = document.createElement("div");
      cause.className = "cause";
      cause.textContent = inc.cause;
      const when = document.createElement("div");
      when.className = "when";
      const start = new Date(inc.started_at);
      if (inc.resolved_at) {
        when.textContent = `${fmtTime(start)} · resolved after ${fmtDuration(new Date(inc.resolved_at) - start)}`;
      } else {
        const ongoing = document.createElement("span");
        ongoing.className = "ongoing";
        ongoing.textContent = "Ongoing";
        when.append(`${fmtTime(start)} · `, ongoing);
      }
      li.append(title, cause, when);
      return li;
    })
  );
}

function connectLive() {
  const live = $("#live");
  const es = new EventSource("/api/events");
  es.onopen = () => live.classList.add("on");
  es.onerror = () => live.classList.remove("on"); // EventSource reconnects by itself
  es.addEventListener("check", (ev) => {
    const m = JSON.parse(ev.data);
    const before = states.get(m.id);
    renderLive(m);
    // Entering or leaving degraded/down opens, escalates or resolves an
    // incident. Startup (unknown -> up) and maintenance never do.
    const bad = (s) => s === "down" || s === "degraded";
    if (before !== m.state && (bad(before) || bad(m.state))) loadIncidents();
  });
}

async function refresh() {
  try {
    await loadStatus();
    await loadIncidents();
  } catch (err) {
    $("#banner").className = "banner banner-unknown";
    $("#banner-text").textContent = "Cannot reach the status server.";
  }
}

refresh();
connectLive();
setInterval(refresh, 60_000);

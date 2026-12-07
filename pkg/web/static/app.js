'use strict';

const $ = (id) => document.getElementById(id);
const body = document.body;

const STATE_CLASSES = ['ok', 'warn', 'bad', 'active', 'pulse'];
const POLL_MS = 2000;
const SNAPSHOT_MS = 10000;
const TIMEOUT_MS = 6000;

// ---------- Small helpers ----------

function setState(el, cls, text) {
  el.classList.remove(...STATE_CLASSES);
  if (cls) el.classList.add(...cls.split(' '));
  el.querySelector('.state-label').textContent = text;
}

function setText(id, text) {
  const el = $(id);
  if (el.textContent !== text) el.textContent = text;
}

// Speak a change once, not on every poll.
const spoken = {};
function announce(key, text) {
  if (spoken[key] === text) return;
  const first = !(key in spoken);
  spoken[key] = text;
  if (!first) $('announcer').textContent = text;
}

function formatPin(pin) {
  const d = (pin || '').replace(/\D/g, '');
  return d.length === 8 ? `${d.slice(0, 3)}-${d.slice(3, 5)}-${d.slice(5)}` : (pin || '—');
}

// Go durations ("26h3m12.5s") to "1 d 2 h", "3 h 4 min", "4 min 12 s".
function formatUptime(d) {
  if (!d) return '—';
  const re = /([\d.]+)(h|ms|m|s|µs|us|ns)/g;
  let secs = 0;
  let m;
  while ((m = re.exec(d))) {
    const v = parseFloat(m[1]);
    secs += { h: 3600, m: 60, s: 1 }[m[2]] * v || 0;
  }
  secs = Math.floor(secs);
  const days = Math.floor(secs / 86400);
  const hrs = Math.floor((secs % 86400) / 3600);
  const mins = Math.floor((secs % 3600) / 60);
  if (days) return `${days} d ${hrs} h`;
  if (hrs) return `${hrs} h ${mins} min`;
  if (mins) return `${mins} min ${secs % 60} s`;
  return `${secs} s`;
}

function formatMB(mb) {
  if (!Number.isFinite(mb)) return '—';
  return mb >= 1024 ? `${(mb / 1024).toFixed(2)} GB` : `${mb >= 100 ? Math.round(mb) : mb.toFixed(1)} MB`;
}

function count(n) {
  return Number.isFinite(n) ? String(n) : '—';
}

function scenarioName(topic, scenarios) {
  const s = (scenarios || []).find((x) => x.topic === topic);
  if (s && s.name) return s.name;
  const m = /Scenario(\d+)$/.exec(topic);
  if (m) return `Object Analytics scenario ${m[1]}`;
  const v = /VMD\/Camera\d+Profile(\d+)$/.exec(topic);
  if (v) return `Motion detection profile ${v[1]}`;
  if (topic.endsWith('MotionAlarm')) return 'Video motion';
  return topic;
}

function meter(id, pct) {
  const bar = $(id);
  const v = Math.max(0, Math.min(100, pct));
  bar.style.width = `${v}%`;
  bar.classList.toggle('high', v >= 80);
}

// ---------- Status ----------

let inFlight = false;
let lastOK = 0;
let failures = 0;
let qrRequested = false;

async function refresh() {
  if (inFlight) return;
  inFlight = true;
  const polledAt = Date.now();
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), TIMEOUT_MS);
  let s;
  try {
    const r = await fetch('api/status', { cache: 'no-store', signal: ctrl.signal });
    if (!r.ok) throw new Error(`HTTP ${r.status}`);
    s = await r.json();
  } catch (e) {
    failures++;
    showOffline();
    return;
  } finally {
    clearTimeout(timer);
    inFlight = false;
  }
  failures = 0;
  lastOK = Date.now();
  render(s, polledAt);
}

function showOffline() {
  // One missed poll is noise; two in a row is an outage.
  if (failures < 2 && lastOK) return;
  body.classList.add('offline');
  $('offline').hidden = false;
  setState($('conn'), 'bad', 'Offline');
  if (lastOK) {
    const t = new Date(lastOK).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
    setText('offline-detail', `Showing the status from ${t}. Retrying automatically.`);
  } else {
    setText('offline-detail', 'Check that the camera is powered and on the network. Retrying automatically.');
    setState($('pair-state'), 'bad', 'Can’t reach Lintel');
    setText('qr-placeholder', 'The code appears once Lintel responds.');
  }
  announce('conn', 'Lintel is not responding');
}

function render(s, polledAt) {
  const wasLoading = body.classList.contains('loading');
  body.classList.remove('loading', 'offline');
  $('offline').hidden = true;
  setState($('conn'), 'ok', 'Connected');
  if (!wasLoading) announce('conn', 'Connected to Lintel');
  else spoken.conn = 'Connected to Lintel';

  setText('version', s.version ? `v${s.version}` : '');
  const name = s.name || 'Camera';
  setText('name', name);
  document.title = `${name} · Lintel`;

  const pin = formatPin(s.pin);
  setText('code', pin);
  setText('steps-code', pin);
  if (!qrRequested) {
    qrRequested = true;
    $('qr').src = 'qr.png';
  }

  renderPairing(s);
  renderNow(s);
  renderMotion(s, polledAt);
  renderSystem(s);
  if (s.fps) document.querySelectorAll('.tier-fps').forEach((el) => { el.textContent = s.fps; });
}

// The Home app handles X-HM:// setup links on iPhone, iPad and Mac.
const appleDevice = /iPhone|iPad|iPod|Macintosh/.test(navigator.userAgent);

function renderPairing(s) {
  const pending = !!s.pairing_pending;
  const paired = !!s.paired && !pending;
  body.classList.toggle('paired', paired);
  body.classList.toggle('unpaired', !paired);
  $('steps').hidden = paired;
  $('reset-area').hidden = !paired;
  $('add-area').hidden = paired || !appleDevice || !s.setup_uri;
  if (s.setup_uri) $('add-home').href = s.setup_uri;
  if (pending) {
    setState($('pair-state'), 'warn', 'Finishing pairing…');
    setText('pair-hint', 'Finish adding the camera in the Home app. If it didn’t work, just try again: Lintel clears an unfinished pairing by itself.');
    announce('pair', 'Finishing pairing');
  } else if (paired) {
    const hub = s.sessions > 0;
    setState($('pair-state'), 'ok', 'Paired with Apple Home');
    setText('pair-hint', hub
      ? 'A home hub is connected. Choose recording options for this camera in the Home app.'
      : 'Paired. Waiting for a home hub to connect.');
    announce('pair', 'Paired with Apple Home');
  } else {
    setState($('pair-state'), 'warn', 'Ready to pair');
    setText('pair-hint', 'Add this camera to Apple Home in three steps.');
    announce('pair', 'Ready to pair');
  }
}

function renderNow(s) {
  let label;
  let cls;
  if (s.stream_ok) { label = 'Live'; cls = 'ok pulse'; }
  else if (s.stream_err) { label = 'Reconnecting'; cls = 'warn'; }
  else { label = 'Starting'; cls = null; }
  setState($('stream'), cls, label);
  announce('stream', `Recording buffer ${label.toLowerCase()}`);

  const detail = $('stream-detail');
  const note = s.stream_ok
    ? (s.last_frame ? `Last frame ${s.last_frame} ago` : '')
    : (s.stream_err || '');
  detail.hidden = !note;
  if (note) setText('stream-detail', note);

  setText('viewers', count(s.viewers));
  setText('remote', count(s.remote));
  setText('sessions', count(s.sessions));
  setText('audio', s.audio ? 'On' : 'Off');
}

// ---------- Motion triggers ----------
//
// The checkboxes are a small editor over motion_topics / motion_all. While
// the user is changing them, or a save is in flight, the poll only updates
// the live dots; a poll that left before the last save landed is ignored.

const motionEdit = {
  dirty: false,     // the user has changed something not yet saved
  saving: false,
  settledAt: 0,     // when the last save finished; older polls are stale
  timer: 0,
  topics: [],       // every topic shown as a checkbox, in display order
};

function renderMotion(s, polledAt) {
  setState($('motion'), s.motion ? 'active' : null, s.motion ? 'Motion detected' : 'Clear');
  $('tab-motion-dot').classList.toggle('on', !!s.motion);

  const scenarios = s.scenarios || [];
  const watched = s.motion_topics || [];
  const active = new Set(s.active_sources || []);
  const hasScenarios = scenarios.length > 0;

  $('triggers').hidden = !hasScenarios;
  $('motion-basic').hidden = hasScenarios;

  if (!hasScenarios) {
    renderBasicSources(watched.length ? watched : ['tns1:VideoSource/MotionAlarm'], active, scenarios);
    return;
  }

  // Scenarios first, then anything else the config watches (kept so a save
  // from this page never silently drops it).
  const topics = scenarios.map((x) => x.topic);
  if (!s.motion_all) for (const t of watched) if (!topics.includes(t)) topics.push(t);

  const editing = motionEdit.dirty || motionEdit.saving || polledAt < motionEdit.settledAt;
  const list = $('trigger-list');
  if (!editing && list.dataset.key !== JSON.stringify(topics)) {
    list.dataset.key = JSON.stringify(topics);
    motionEdit.topics = topics;
    list.replaceChildren(...topics.map((t) => triggerRow(t, scenarioName(t, scenarios))));
  }

  for (const row of list.children) {
    const on = active.has(row.dataset.topic);
    row.classList.toggle('on', on);
    row.querySelector('.live').hidden = !on;
  }

  if (!editing) {
    const all = !!s.motion_all;
    $('motion-all').checked = all;
    const set = new Set(watched);
    for (const box of list.querySelectorAll('input')) box.checked = all || set.has(box.value);
  }
}

function triggerRow(topic, name) {
  const label = document.createElement('label');
  label.className = 'trigger';
  label.dataset.topic = topic;
  const box = document.createElement('input');
  box.type = 'checkbox';
  box.value = topic;
  const text = document.createElement('span');
  text.className = 'trigger-text';
  const title = document.createElement('span');
  title.className = 'trigger-name';
  title.textContent = name;
  text.append(title);
  const live = document.createElement('span');
  live.className = 'live';
  live.hidden = true;
  const dot = document.createElement('span');
  dot.className = 'dot';
  dot.setAttribute('aria-hidden', 'true');
  live.append(dot, document.createTextNode('Detecting'));
  label.append(box, text, live);
  return label;
}

function renderBasicSources(topics, active, scenarios) {
  const list = $('sources');
  const key = JSON.stringify([topics, [...active]]);
  if (list.dataset.key === key) return;
  list.dataset.key = key;
  list.replaceChildren(...topics.map((t) => {
    const li = document.createElement('li');
    const on = active.has(t);
    if (on) li.className = 'on';
    const dot = document.createElement('span');
    dot.className = 'dot';
    dot.setAttribute('aria-hidden', 'true');
    const label = document.createElement('span');
    label.textContent = scenarioName(t, scenarios);
    li.append(dot, label);
    if (on) {
      const tag = document.createElement('span');
      tag.className = 'firing';
      tag.textContent = 'Detecting';
      li.append(tag);
    }
    return li;
  }));
}

let saveStateTimer = 0;
function setSaveState(cls, text) {
  const el = $('motion-save');
  clearTimeout(saveStateTimer);
  if (cls === 'ok') saveStateTimer = setTimeout(() => { el.textContent = ''; }, 6000);
  el.className = `save-state ${cls || ''}`.trim();
  el.setAttribute('role', cls === 'bad' ? 'alert' : 'status');
  el.textContent = text;
}

function wireMotion() {
  const all = $('motion-all');
  const list = $('trigger-list');
  const boxes = () => [...list.querySelectorAll('input')];

  all.addEventListener('change', () => {
    // All on: every box reads as watched. All off: start from every scenario
    // explicitly, so nothing changes until the user unticks one.
    for (const b of boxes()) b.checked = true;
    queueSave();
  });

  list.addEventListener('change', (e) => {
    if (!(e.target instanceof HTMLInputElement)) return;
    const chosen = boxes().filter((b) => b.checked);
    if (chosen.length === 0) {
      // An empty list means "all", which is the opposite of what unticking
      // the last box suggests. Keep one and say why.
      e.target.checked = true;
      setSaveState('warn', 'Keep at least one scenario, or choose All scenarios.');
      return;
    }
    all.checked = false;
    queueSave();
  });
}

function queueSave() {
  motionEdit.dirty = true;
  setSaveState('', 'Saving…');
  clearTimeout(motionEdit.timer);
  // A short pause lets several quick clicks become one save.
  motionEdit.timer = setTimeout(saveMotion, 500);
}

async function saveMotion() {
  if (motionEdit.saving) { motionEdit.timer = setTimeout(saveMotion, 300); return; }
  const topics = $('motion-all').checked
    ? []
    : [...$('trigger-list').querySelectorAll('input')].filter((b) => b.checked).map((b) => b.value);
  motionEdit.dirty = false;
  motionEdit.saving = true;
  $('triggers').setAttribute('aria-busy', 'true');
  try {
    const r = await fetch('api/motion-topics', {
      method: 'POST',
      headers: { 'X-Lintel': '1', 'Content-Type': 'application/json' },
      body: JSON.stringify({ topics }),
    });
    if (!r.ok) throw new Error((await r.text()).trim() || `HTTP ${r.status}`);
    if (!motionEdit.dirty) setSaveState('ok', topics.length ? 'Saved. Recording on the chosen scenarios.' : 'Saved. Recording on every scenario.');
  } catch (e) {
    // Drop the local edit so the next poll shows what the camera really uses.
    if (!motionEdit.dirty) setSaveState('bad', `Couldn’t save: ${e.message}. Showing the current setting.`);
    $('trigger-list').dataset.key = '';
  } finally {
    motionEdit.saving = false;
    motionEdit.settledAt = Date.now();
    $('triggers').removeAttribute('aria-busy');
  }
}

function renderSystem(s) {
  setText('uptime', formatUptime(s.uptime));
  setText('memory', formatMB(s.memory_mb));
  setText('goroutines', count(s.goroutines));

  const sys = s.system;
  const has = !!sys;
  for (const id of ['camera-cpu', 'lintel-cpu', 'camera-mem']) {
    $(id).parentElement.classList.toggle('na', !has);
  }
  if (!has) {
    setText('camera-cpu', '—');
    setText('lintel-cpu', '—');
    setText('camera-mem', '—');
    return;
  }
  const pct = (v) => (Number.isFinite(v) ? `${v.toFixed(1)}%` : '—');
  setText('camera-cpu', pct(s.camera_cpu));
  setText('lintel-cpu', pct(s.lintel_cpu));
  meter('camera-cpu-bar', s.camera_cpu || 0);
  meter('lintel-cpu-bar', s.lintel_cpu || 0);

  const totalMB = sys.mem_total_kb ? sys.mem_total_kb / 1024 : 0;
  const free = s.camera_mem_free_mb;
  setText('camera-mem', `${formatMB(free)} free`);
  // The bar shows memory in use, so it fills up as the camera gets tight.
  meter('camera-mem-bar', totalMB ? 100 * (1 - free / totalMB) : 0);
}

// ---------- Pairing code image ----------

function wireQR() {
  const img = $('qr');
  img.addEventListener('load', () => {
    img.hidden = false;
    $('qr-placeholder').hidden = true;
  });
  img.addEventListener('error', () => {
    img.hidden = true;
    $('qr-placeholder').hidden = false;
    $('qr-placeholder').textContent = 'QR code unavailable. Enter the setup code instead.';
    qrRequested = false; // try again on the next poll
  });
}

// ---------- Preview ----------

let snapshotBusy = false;

function refreshSnapshot() {
  if (snapshotBusy || document.hidden) return;
  snapshotBusy = true;
  const img = $('snapshot');
  const next = new Image();
  next.onload = () => {
    snapshotBusy = false;
    img.src = next.src;
    img.alt = `Snapshot from ${$('name').textContent}`;
    img.hidden = false;
    $('frame-empty').hidden = true;
    const t = new Date().toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
    setText('snapshot-meta', `Updated ${t}`);
  };
  next.onerror = () => {
    snapshotBusy = false;
    if (img.hidden) {
      $('frame-empty').hidden = false;
      setText('frame-empty', 'No picture yet. Lintel shows one once the camera stream is running.');
    }
    setText('snapshot-meta', img.hidden ? 'Retrying every 10 seconds' : 'Last update failed. Retrying');
  };
  next.src = `snapshot.jpg?t=${Date.now()}`;
}

// ---------- Reset pairing ----------

function wireReset() {
  const resetBtn = $('reset');
  const box = $('reset-confirm');
  const yes = $('reset-yes');
  const no = $('reset-no');
  const err = $('reset-error');

  const open = () => {
    err.hidden = true;
    box.hidden = false;
    resetBtn.hidden = true;
    resetBtn.setAttribute('aria-expanded', 'true');
    no.focus();
  };
  const close = (refocus) => {
    box.hidden = true;
    resetBtn.hidden = false;
    resetBtn.setAttribute('aria-expanded', 'false');
    if (refocus) resetBtn.focus();
  };

  resetBtn.addEventListener('click', open);
  no.addEventListener('click', () => close(true));
  box.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && !yes.disabled) close(true);
  });

  yes.addEventListener('click', async () => {
    yes.disabled = true;
    no.disabled = true;
    yes.textContent = 'Removing…';
    box.setAttribute('aria-busy', 'true');
    try {
      const r = await fetch('api/reset-pairing', { method: 'POST', headers: { 'X-Lintel': '1' } });
      if (!r.ok) throw new Error((await r.text()).trim() || `HTTP ${r.status}`);
      close(false);
      $('main').focus();
    } catch (e) {
      close(true);
      err.textContent = `Couldn’t reset pairing: ${e.message}. Try again.`;
      err.hidden = false;
    } finally {
      yes.disabled = false;
      no.disabled = false;
      yes.textContent = 'Remove from Apple Home';
      box.removeAttribute('aria-busy');
      refresh();
    }
  });
}

// ---------- Tabs ----------

// One section at a time; the URL hash (#motion, #video, #system) keeps the
// choice across reloads. Arrow keys, Home and End move between tabs.
function wireTabs() {
  const tabs = [...document.querySelectorAll('[role="tab"]')];
  const select = (tab, focus) => {
    for (const t of tabs) {
      const on = t === tab;
      t.setAttribute('aria-selected', on);
      t.tabIndex = on ? 0 : -1;
      $(t.getAttribute('aria-controls')).hidden = !on;
    }
    if (focus) tab.focus();
    const name = tab.id.slice(4);
    const hash = name === 'overview' ? '' : `#${name}`;
    if (location.hash !== hash) history.replaceState(null, '', hash || location.pathname + location.search);
  };
  const fromHash = () => $(`tab-${location.hash.slice(1)}`) || tabs[0];
  tabs.forEach((t, i) => {
    t.addEventListener('click', () => select(t, false));
    t.addEventListener('keydown', (e) => {
      const next = { ArrowRight: i + 1, ArrowLeft: i - 1, Home: 0, End: tabs.length - 1 }[e.key];
      if (next === undefined) return;
      e.preventDefault();
      select(tabs[(next + tabs.length) % tabs.length], true);
    });
  });
  window.addEventListener('hashchange', () => select(fromHash(), false));
  select(fromHash(), false);
}

// ---------- Start ----------

wireTabs();
wireQR();
wireReset();
wireMotion();
refresh();
refreshSnapshot();
setInterval(refresh, POLL_MS);
setInterval(refreshSnapshot, SNAPSHOT_MS);
document.addEventListener('visibilitychange', () => {
  if (!document.hidden) { refresh(); refreshSnapshot(); }
});

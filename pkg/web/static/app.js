'use strict';

const $ = (id) => document.getElementById(id);
const body = document.body;

const STATE_CLASSES = ['ok', 'warn', 'bad', 'active', 'pulse'];
const POLL_MS = 2000;
const SNAPSHOT_MS = 10000;
const TIMEOUT_MS = 6000;
const PENDING_STUCK_MS = 2 * 60 * 1000;

// ---------- Small helpers ----------

function setState(el, cls, text) {
  el.classList.remove(...STATE_CLASSES);
  if (cls) el.classList.add(...cls.split(' '));
  const label = el.querySelector('.state-label');
  if (label.textContent !== text) label.textContent = text;
}

function setText(id, text) {
  const el = $(id);
  if (el.textContent !== text) el.textContent = text;
}

// A row note: shown when there is something to say.
function setNote(id, text) {
  $(id).hidden = !text;
  if (text) setText(id, text);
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

function clock(d) {
  return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
}

// "just now", "4 min ago", "2 h ago", or a date for anything older.
function ago(d, now) {
  const s = Math.max(0, Math.round((now - d) / 1000));
  if (s < 10) return 'just now';
  if (s < 60) return `${s} s ago`;
  if (s < 3600) return `${Math.floor(s / 60)} min ago`;
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`;
  return d.toLocaleDateString([], { day: 'numeric', month: 'short' });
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

function dot() {
  const d = document.createElement('span');
  d.className = 'dot';
  d.setAttribute('aria-hidden', 'true');
  return d;
}

// ---------- Status ----------

let inFlight = false;
let lastOK = 0;
let failures = 0;
let qrRequested = false;
let last = null; // the latest status

async function refresh() {
  if (inFlight || document.hidden) return;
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
  last = s;
  render(s, polledAt);
}

// While Lintel is unreachable, nothing on the page can be changed: a save
// would only fail.
function setControlsEnabled(on) {
  $('triggers').disabled = !on;
  for (const id of ['reset', 'reset-yes']) $(id).disabled = !on;
}

function showOffline() {
  // One missed poll is noise; two in a row is an outage.
  if (failures < 2 && lastOK) return;
  body.classList.add('offline');
  $('offline').hidden = false;
  setControlsEnabled(false);
  setState($('conn'), 'bad', 'Offline');
  if (lastOK) {
    setText('offline-detail', `Showing the status from ${clock(new Date(lastOK))}. Retrying automatically.`);
  } else {
    setText('offline-detail', 'Check that the camera is powered and on the network. Retrying automatically.');
    setState($('pair-state'), 'bad', 'Can’t reach Lintel');
    setText('qr-placeholder', 'The code appears once Lintel responds.');
  }
  announce('conn', 'Lintel is not responding');
}

function render(s, polledAt) {
  const wasLoading = body.classList.contains('loading');
  const wasOffline = body.classList.contains('offline');
  body.classList.remove('loading', 'offline');
  $('offline').hidden = true;
  if (wasOffline || wasLoading) setControlsEnabled(true);
  setState($('conn'), 'ok', 'Connected');
  if (!wasLoading) announce('conn', 'Connected to Lintel');
  else spoken.conn = 'Connected to Lintel';

  setText('sys-version', s.version || '—');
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
  renderLastEvent(s);
  renderMotion(s, polledAt);
  renderEvents(s);
  renderVideo(s);
  renderSystem(s);
}

// The Home app handles X-HM:// setup links on iPhone, iPad and Mac.
const appleDevice = /iPhone|iPad|iPod|Macintosh/.test(navigator.userAgent);
let pendingSince = 0;
let wasPaired = null;

function renderPairing(s) {
  const pending = !!s.pairing_pending;
  const paired = !!s.paired && !pending;
  body.classList.toggle('paired', paired);
  body.classList.toggle('unpaired', !paired);
  $('steps').hidden = paired;
  $('reset-area').hidden = !paired;
  $('add-area').hidden = paired || !appleDevice || !s.setup_uri;
  if (s.setup_uri) $('add-home').href = s.setup_uri;

  // Unpaired, the code is the point of the page; paired, it folds away
  // (opened again only if the user asks).
  if (paired !== wasPaired) $('code-details').open = !paired;
  wasPaired = paired;

  pendingSince = pending ? (pendingSince || Date.now()) : 0;
  let cls;
  let label;
  let hint;
  if (pending) {
    cls = 'warn';
    label = 'Finishing pairing…';
    hint = Date.now() - pendingSince > PENDING_STUCK_MS
      ? 'Didn’t finish? Start again in the Home app. Lintel clears an unfinished pairing by itself.'
      : 'Finish adding the camera in the Home app.';
  } else if (paired) {
    cls = 'ok';
    label = 'Paired with Apple Home';
    hint = s.sessions > 0
      ? 'Choose when it records in the Home app: the camera’s Recording Options.'
      : 'Waiting for a home hub. Recording needs a HomePod or Apple TV set up as a home hub.';
  } else {
    cls = 'warn';
    label = 'Ready to pair';
    hint = 'Add this camera to Apple Home in three steps.';
  }
  setState($('pair-state'), cls, label);
  setText('pair-hint', hint);
  announce('pair', label);

  setState($('sys-pair'), paired ? 'ok' : 'warn', paired ? 'Paired with Apple Home' : (pending ? 'Finishing pairing' : 'Not paired'));
  setText('sys-pair-hint', paired
    ? 'Removing it here is the same as removing it in the Home app.'
    : 'Add it to Apple Home from the Overview tab.');
}

function renderNow(s) {
  const hubs = s.sessions || 0;
  if (!s.paired) {
    setState($('hubs'), null, 'Not paired');
    setNote('hubs-note', '');
  } else if (hubs > 0) {
    setState($('hubs'), 'ok', hubs === 1 ? 'Connected' : `${hubs} connected`);
    setNote('hubs-note', '');
  } else {
    setState($('hubs'), 'warn', 'None');
    setNote('hubs-note', 'Recording is paused until a home hub connects.');
  }

  let label;
  let cls;
  if (s.stream_ok) { label = 'Live'; cls = 'ok'; }
  else if (s.stream_err) { label = 'Reconnecting'; cls = 'warn'; }
  else { label = 'Starting'; cls = null; }
  setState($('stream'), cls, label);
  announce('stream', `Camera stream ${label.toLowerCase()}`);
  setNote('stream-detail', s.stream_ok
    ? (s.last_frame ? `Last frame ${s.last_frame} ago` : '')
    : (s.stream_err || ''));

  const n = (v) => (v ? count(v) : 'None');
  setText('viewers', `${n(s.viewers)} at home, ${s.remote ? count(s.remote) : 'none'} away`);
  setText('audio', s.audio ? 'On' : 'Off');
  setNote('audio-note', s.audio ? '' : (s.on_camera
    ? 'Turn it on in Lintel’s settings on the camera’s Apps page.'
    : 'Turn it on with "audio" in the config.'));
}

// ---------- Motion events ----------

// What Apple Home did with an event: [state class, text].
function outcome(e, s, now) {
  const ended = e.end ? new Date(e.end) : null;
  const since = ended ? now - ended : 0;
  switch (e.upload) {
    case 'uploaded': {
      const secs = Math.round(e.clip_seconds || 0);
      return ['ok', secs ? `${secs} s clip saved to iCloud` : 'Clip saved to iCloud'];
    }
    case 'uploading': return ['active', 'Saving clip to iCloud…'];
    case 'failed': return ['bad', `Clip not saved: ${e.upload_err || 'upload failed'}`];
    default:
  }
  if (e.verdict === 'skip') return [null, 'Not recorded: the Home app’s Recording Options skipped it'];
  if (e.verdict === 'record') {
    return since > 2 * 60 * 1000
      ? ['warn', 'Home asked to record, but never asked for the clip']
      : ['active', 'Home is recording…'];
  }
  if (!ended) return ['active', 'Motion now, reported to Apple Home'];
  if (!s.paired) return [null, 'Not sent: not paired with Apple Home'];
  if (e.no_hub || !s.sessions) return ['warn', 'Not recorded: no home hub was connected'];
  if (since < 30 * 1000) return [null, 'Waiting for the home hub…'];
  return ['warn', 'The home hub didn’t respond'];
}

function sourcesText(e, s) {
  const names = (e.sources || []).map((t) => scenarioName(t, s.scenarios));
  return names.length ? names.join(', ') : 'Motion';
}

// An outcome line: coloured text, no dot (dots are for live state).
function setOutcome(el, cls, text) {
  el.className = `outcome ${cls || ''}`.trim();
  if (el.textContent !== text) el.textContent = text;
}

function renderLastEvent(s) {
  const box = $('last-event');
  const e = (s.events || [])[0];
  box.hidden = !s.paired || !!s.pairing_pending;
  if (box.hidden) return;
  const now = Date.now();
  if (!e) {
    setOutcome($('last-outcome'), null, 'None since Lintel started');
    setText('last-when', `Started ${formatUptime(s.uptime)} ago`);
    return;
  }
  const [cls, text] = outcome(e, s, now);
  setOutcome($('last-outcome'), cls, text);
  const start = new Date(e.start);
  setText('last-when', `${sourcesText(e, s)}, ${ago(start, now)} (${clock(start)})`);
  announce('event', text);
}

function renderEvents(s) {
  const events = s.events || [];
  const list = $('events');
  $('events-empty').hidden = events.length > 0;
  const now = Date.now();
  const rows = events.map((e) => {
    const [cls, text] = outcome(e, s, now);
    const start = new Date(e.start);
    return { key: `${e.start}|${cls}|${text}|${ago(start, now)}`, e, cls, text, start };
  });
  const key = rows.map((r) => r.key).join('\n');
  if (list.dataset.key === key) return;
  list.dataset.key = key;
  list.replaceChildren(...rows.map(({ e, cls, text, start }) => {
    const li = document.createElement('li');
    const head = document.createElement('div');
    head.className = 'event-head';
    const what = document.createElement('span');
    what.className = 'event-what';
    what.textContent = sourcesText(e, s);
    const when = document.createElement('time');
    when.dateTime = e.start;
    when.className = 'meta';
    when.textContent = `${clock(start)} (${ago(start, now)})`;
    head.append(what, when);
    const out = document.createElement('p');
    setOutcome(out, cls, text);
    li.append(head, out);
    return li;
  }));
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
  changed: null,    // the row the user last changed, to mark it saved
};

function renderMotion(s, polledAt) {
  const label = s.motion ? 'Motion detected' : 'No motion';
  setState($('motion'), s.motion ? 'active' : null, label);
  $('tab-motion-dot').classList.toggle('on', !!s.motion);
  $('tab-motion').setAttribute('aria-label', s.motion ? 'Motion, motion detected' : 'Motion');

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
    showAllState(all);
  }
}

// With All on, each scenario is included and can't be unticked on its own.
function showAllState(all) {
  for (const row of $('trigger-list').children) {
    row.classList.toggle('included', all);
    const box = row.querySelector('input');
    box.disabled = all;
    if (all) box.checked = true;
    row.querySelector('.trigger-sub').hidden = !all;
  }
}

function triggerRow(topic, name) {
  const label = document.createElement('label');
  label.className = 'trigger';
  label.dataset.topic = topic;
  const box = document.createElement('input');
  box.type = 'checkbox';
  box.className = 'switch';
  box.value = topic;
  const text = document.createElement('span');
  text.className = 'trigger-text';
  const title = document.createElement('span');
  title.className = 'trigger-name';
  title.textContent = name;
  const sub = document.createElement('span');
  sub.className = 'trigger-sub';
  sub.textContent = 'Included by All scenarios';
  sub.hidden = true;
  text.append(title, sub);
  const live = document.createElement('span');
  live.className = 'live';
  live.hidden = true;
  live.append(dot(), document.createTextNode('Motion now'));
  const saved = document.createElement('span');
  saved.className = 'saved';
  saved.hidden = true;
  saved.textContent = 'Saved';
  label.append(text, live, saved, box);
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
    const label = document.createElement('span');
    label.textContent = scenarioName(t, scenarios);
    li.append(dot(), label);
    if (on) {
      const tag = document.createElement('span');
      tag.className = 'firing';
      tag.textContent = 'Motion now';
      li.append(tag);
    }
    return li;
  }));
}

let saveStateTimer = 0;
function setSaveState(cls, text, keep) {
  const el = $('motion-save');
  clearTimeout(saveStateTimer);
  if (!keep && cls !== 'bad') saveStateTimer = setTimeout(() => { el.textContent = ''; }, 8000);
  el.className = `save-state ${cls || ''}`.trim();
  el.setAttribute('role', cls === 'bad' ? 'alert' : 'status');
  el.textContent = text;
}

// A short "Saved" beside the row that was changed, where the eye already is.
function markSaved(row) {
  if (!row || !row.isConnected) return;
  const tag = row.querySelector('.saved');
  tag.hidden = false;
  clearTimeout(tag.timer);
  tag.timer = setTimeout(() => { tag.hidden = true; }, 2000);
}

function wireMotion() {
  const all = $('motion-all');
  const list = $('trigger-list');
  const boxes = () => [...list.querySelectorAll('input')];

  all.addEventListener('change', () => {
    // All on: every scenario is included. All off: start from every
    // scenario chosen explicitly, so nothing changes until one is unticked;
    // only scenarios added later stop being included.
    for (const b of boxes()) b.checked = true;
    showAllState(all.checked);
    motionEdit.changed = all.closest('.trigger');
    queueSave(all.checked ? '' : 'Choose scenarios below. Scenarios added later won’t be included.');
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
    motionEdit.changed = e.target.closest('.trigger');
    queueSave('');
  });
}

function queueSave(message) {
  motionEdit.dirty = true;
  motionEdit.message = message;
  clearTimeout(motionEdit.timer);
  // A short pause lets several quick clicks become one save.
  motionEdit.timer = setTimeout(saveMotion, 500);
}

async function saveMotion() {
  if (motionEdit.saving) { motionEdit.timer = setTimeout(saveMotion, 300); return; }
  const topics = $('motion-all').checked
    ? []
    : [...$('trigger-list').querySelectorAll('input')].filter((b) => b.checked).map((b) => b.value);
  const row = motionEdit.changed;
  const message = motionEdit.message;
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
    if (!motionEdit.dirty) {
      markSaved(row);
      if (message) setSaveState('', message, true);
      else setSaveState('ok', topics.length ? 'Saved.' : 'Saved. Reporting every scenario.');
    }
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

// ---------- Video ----------

function renderVideo(s) {
  const tiers = s.tiers || [];
  const tbody = $('tiers');
  const key = JSON.stringify(tiers);
  if (tiers.length && tbody.dataset.key !== key) {
    tbody.dataset.key = key;
    tbody.replaceChildren(...tiers.map((t) => {
      const tr = document.createElement('tr');
      const th = document.createElement('th');
      th.scope = 'row';
      th.textContent = t.name;
      const cells = [`${t.width} × ${t.height}`, `${t.fps} fps`, `${(t.max_kbps / 1000).toFixed(1)} Mbps`];
      tr.append(th, ...cells.map((c) => {
        const td = document.createElement('td');
        td.textContent = c;
        return td;
      }));
      return tr;
    }));
  }
  // On the camera, link straight to where the setting lives.
  const where = $('fps-where');
  if (s.on_camera && !where.querySelector('a')) {
    const a = document.createElement('a');
    a.href = '/camera/index.html#/apps';
    a.target = '_top';
    a.textContent = 'the camera’s Apps page';
    where.replaceChildren('set in Lintel’s settings on ', a);
  } else if (!s.on_camera && where.dataset.pc !== '1') {
    where.dataset.pc = '1';
    where.textContent = 'set with "fps" in the config';
  }
}

// ---------- System ----------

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

// ---------- Pairing code ----------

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

// The camera serves plain HTTP, where navigator.clipboard is unavailable;
// fall back to a selection copy.
async function copyText(text) {
  if (navigator.clipboard && window.isSecureContext) {
    await navigator.clipboard.writeText(text);
    return;
  }
  const ta = document.createElement('textarea');
  ta.value = text;
  ta.setAttribute('readonly', '');
  ta.style.position = 'fixed';
  ta.style.opacity = '0';
  document.body.append(ta);
  ta.select();
  const ok = document.execCommand('copy');
  ta.remove();
  if (!ok) throw new Error('copy failed');
}

function wireCopy() {
  let timer = 0;
  $('copy-code').addEventListener('click', async () => {
    const digits = $('code').textContent.replace(/\D/g, '');
    if (digits.length !== 8) return;
    try {
      await copyText(digits);
      setText('copy-state', 'Copied');
    } catch {
      setText('copy-state', 'Couldn’t copy. Select the code instead.');
    }
    clearTimeout(timer);
    timer = setTimeout(() => setText('copy-state', ''), 3000);
  });
}

// ---------- Preview ----------

let snapshotBusy = false;

function overviewShown() {
  return !$('panel-overview').hidden;
}

function refreshSnapshot() {
  if (snapshotBusy || document.hidden || !overviewShown()) return;
  snapshotBusy = true;
  const img = $('snapshot');
  const next = new Image();
  next.onload = () => {
    snapshotBusy = false;
    img.src = next.src;
    img.alt = `Snapshot from ${$('name').textContent}`;
    img.hidden = false;
    $('frame-empty').hidden = true;
    setText('snapshot-meta', `Updated ${clock(new Date())}`);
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

// ---------- Remove from Apple Home ----------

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
    let removed = false;
    try {
      const r = await fetch('api/reset-pairing', { method: 'POST', headers: { 'X-Lintel': '1' } });
      if (!r.ok) throw new Error((await r.text()).trim() || `HTTP ${r.status}`);
      removed = true;
      close(false);
    } catch (e) {
      close(true);
      err.textContent = `Couldn’t remove it: ${e.message}. Try again.`;
      err.hidden = false;
    } finally {
      yes.disabled = false;
      no.disabled = false;
      yes.textContent = 'Remove from Apple Home';
      box.removeAttribute('aria-busy');
      await refresh();
    }
    // Next step is adding it again, which happens on Overview.
    if (removed) {
      selectTab($('tab-overview'), false);
      $('main').focus();
    }
  });
}

// ---------- Tabs ----------

// One section at a time; the URL hash (#motion, #video, #system) keeps the
// choice across reloads. Arrow keys, Home and End move between tabs.
let selectTab = () => {};

function wireTabs() {
  const tabs = [...document.querySelectorAll('[role="tab"]')];
  selectTab = (tab, focus) => {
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
    if (name === 'overview') refreshSnapshot();
  };
  const fromHash = () => $(`tab-${location.hash.slice(1)}`) || tabs[0];
  tabs.forEach((t, i) => {
    t.addEventListener('click', () => selectTab(t, false));
    t.addEventListener('keydown', (e) => {
      const next = { ArrowRight: i + 1, ArrowDown: i + 1, ArrowLeft: i - 1, ArrowUp: i - 1, Home: 0, End: tabs.length - 1 }[e.key];
      if (next === undefined) return;
      e.preventDefault();
      selectTab(tabs[(next + tabs.length) % tabs.length], true);
    });
  });
  window.addEventListener('hashchange', () => selectTab(fromHash(), false));
  // Buttons that open another section ("Motion events" on Overview).
  for (const b of document.querySelectorAll('[data-goto]')) {
    b.addEventListener('click', () => selectTab($(b.dataset.goto), true));
  }
  selectTab(fromHash(), false);
}

// ---------- Start ----------

wireTabs();
wireQR();
wireCopy();
wireReset();
wireMotion();
refresh();
refreshSnapshot();
setInterval(refresh, POLL_MS);
setInterval(refreshSnapshot, SNAPSHOT_MS);
document.addEventListener('visibilitychange', () => {
  if (!document.hidden) { refresh(); refreshSnapshot(); }
});

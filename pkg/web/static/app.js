'use strict';

const $ = (id) => document.getElementById(id);

function setState(el, cls, text) {
  el.className = el.className.split(' ').filter((c) => !['ok', 'warn', 'bad', 'active'].includes(c)).join(' ');
  if (cls) el.classList.add(cls);
  el.querySelector('span:last-child').textContent = text;
}

function formatPin(pin) {
  const d = (pin || '').replace(/\D/g, '');
  return d.length === 8 ? `${d.slice(0, 3)}-${d.slice(3, 5)}-${d.slice(5)}` : pin;
}

function scenarioName(topic, scenarios) {
  const s = (scenarios || []).find((x) => x.topic === topic);
  if (s) return s.name;
  const m = /Scenario(\d+)$/.exec(topic);
  if (m) return `Object Analytics scenario ${m[1]}`;
  if (topic.endsWith('MotionAlarm')) return 'Video motion';
  return topic;
}

let qrLoaded = false;

async function refresh() {
  let s;
  try {
    const r = await fetch('api/status', { cache: 'no-store' });
    if (!r.ok) throw new Error(r.statusText);
    s = await r.json();
  } catch (e) {
    setState($('pair-state'), 'bad', 'Lintel is not responding');
    return;
  }

  $('version').textContent = `v${s.version}`;
  $('name').textContent = s.name;
  document.title = `${s.name} · Lintel`;
  $('code').textContent = formatPin(s.pin);
  if (!qrLoaded) { $('qr').src = 'qr.png'; qrLoaded = true; }

  document.body.classList.toggle('paired', s.paired);
  if (s.paired) {
    setState($('pair-state'), 'ok', 'Paired with Apple Home');
    $('pair-hint').textContent = s.sessions > 0
      ? 'Your home hub is connected. Recording options are set in the Home app.'
      : 'Paired, waiting for a home hub to connect.';
    $('reset-area').hidden = false;
  } else {
    setState($('pair-state'), 'warn', 'Ready to pair');
    $('pair-hint').textContent = 'In the Home app, tap + then Add Accessory, and scan this code.';
    $('reset-area').hidden = true;
  }

  const streamEl = $('stream');
  streamEl.textContent = s.stream_ok ? 'Live' : (s.stream_err ? 'Reconnecting' : 'Starting…');
  streamEl.title = s.stream_ok ? `Last frame ${s.last_frame || '0s'} ago` : (s.stream_err || '');
  $('viewers').textContent = s.viewers;
  $('remote').textContent = s.remote;
  $('audio').textContent = s.audio ? 'On' : 'Off';
  $('sessions').textContent = s.sessions;

  setState($('motion'), s.motion ? 'active' : null, s.motion ? 'Motion detected' : 'No motion');
  const topics = (s.motion_topics && s.motion_topics.length)
    ? s.motion_topics
    : (s.scenarios || []).map((x) => x.topic);
  const active = new Set(s.active_sources || []);
  const list = $('sources');
  list.replaceChildren(...topics.map((t) => {
    const li = document.createElement('li');
    li.className = active.has(t) ? 'on' : '';
    const dot = document.createElement('span');
    dot.className = 'dot';
    li.append(dot, document.createTextNode(scenarioName(t, s.scenarios)));
    return li;
  }));

  $('uptime').textContent = s.uptime;
  $('memory').textContent = `${s.memory_mb.toFixed(1)} MB`;
  $('goroutines').textContent = s.goroutines;
  const pct = (v) => (s.system ? `${v.toFixed(1)}%` : '—');
  $('camera-cpu').textContent = pct(s.camera_cpu);
  $('lintel-cpu').textContent = pct(s.lintel_cpu);
  $('camera-mem').textContent = s.system ? `${Math.round(s.camera_mem_free_mb)} MB` : '—';
}

function refreshSnapshot() {
  const img = $('snapshot');
  const next = new Image();
  next.onload = () => {
    img.src = next.src;
    $('snapshot-meta').textContent = `Updated ${new Date().toLocaleTimeString()}`;
  };
  next.src = `snapshot.jpg?t=${Date.now()}`;
}

function wireReset() {
  const confirmBox = $('reset-confirm');
  $('reset').addEventListener('click', () => { confirmBox.hidden = false; $('reset').hidden = true; });
  $('reset-no').addEventListener('click', () => { confirmBox.hidden = true; $('reset').hidden = false; });
  $('reset-yes').addEventListener('click', async () => {
    $('reset-yes').disabled = true;
    try {
      const r = await fetch('api/reset-pairing', { method: 'POST', headers: { 'X-Lintel': '1' } });
      if (!r.ok) throw new Error(await r.text());
    } catch (e) {
      alertInline(`Reset failed: ${e.message}`);
    } finally {
      $('reset-yes').disabled = false;
      confirmBox.hidden = true;
      $('reset').hidden = false;
      refresh();
    }
  });
}

function alertInline(text) {
  $('pair-hint').textContent = text;
}

wireReset();
refresh();
refreshSnapshot();
setInterval(refresh, 2000);
setInterval(refreshSnapshot, 10000);

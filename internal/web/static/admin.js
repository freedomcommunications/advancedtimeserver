const $ = id => document.getElementById(id);
const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
let data = null, host = location.hostname, srvSkew = 0;
const selected = new Set();

async function api(path, body) {
  const opt = body === undefined ? {} : {method: 'POST', headers: {'Content-Type': 'application/json', 'X-Requested-With': 'advntp'}, body: JSON.stringify(body)};
  const r = await fetch(path, opt);
  if (r.status === 401) { location.href = '/login'; throw new Error('login'); }
  const j = await r.json();
  if (!r.ok) throw new Error(j.error || r.statusText);
  return j;
}
const zero = t => !t || String(t).startsWith('0001');
const ago = t => {
  if (zero(t)) return '<span class="muted">never</span>';
  const s = (Date.now() - new Date(t)) / 1000;
  if (s < 60) return Math.max(0, Math.round(s)) + 's ago';
  if (s < 3600) return Math.round(s / 60) + 'm ago';
  if (s < 86400) return Math.round(s / 3600) + 'h ago';
  return new Date(t).toLocaleString();
};
const pill = (txt, cls) => `<span class="pill ${cls}">${esc(txt)}</span>`;
const stat = (v, l) => `<div class="stat"><b>${v}</b><span>${esc(l)}</span></div>`;
const algName = t => ({AES256: 'AES-256-CMAC', AES128: 'AES-128-CMAC', SHA1: 'SHA1', MD5: 'MD5'})[t] || t;
const fmtOff = v => (v >= 0 ? '+' : '−') + (Math.abs(v) >= 1000 ? (Math.abs(v) / 1000).toFixed(2) + ' s' : Math.abs(v).toFixed(Math.abs(v) < 10 ? 2 : 1) + ' ms');
const offCls = v => Math.abs(v) < 50 ? 'ok' : Math.abs(v) < 500 ? 'warn' : 'bad';
const dot = (c) => `<span class="dot ${c}"></span>`;
const pad = (n, w = 2) => String(n).padStart(w, '0');

// tabs
function showTab(t) {
  document.querySelectorAll('#tabs button').forEach(x => x.classList.toggle('on', x.dataset.t === t));
  document.querySelectorAll('main > section').forEach(s => s.classList.toggle('hide', s.id !== 't-' + t));
}
document.querySelectorAll('#tabs button').forEach(b => b.onclick = () => showTab(b.dataset.t));

async function load() {
  const t0 = Date.now();
  data = await api('/api/admin/overview');
  srvSkew = data.server_now_ms - (t0 + Date.now()) / 2;
  render();
}

// ---------------- render ----------------
function render() {
  const s = data.status, st = data.stats;
  $('ver').textContent = data.version || '';
  $('me').textContent = 'signed in as ' + data.me;
  renderMaster(s, st);

  const ups = s.upstreams || [];
  $('upCard').classList.toggle('hide', ups.length === 0);
  $('upCard').style.gridColumn = '';
  const upState = u => !u.ok ? `<span class="small" style="color:var(--bad)">${esc(u.error)}</span>`
    : u.state === 'used' ? pill('used', 'ok')
    : u.state === 'rejected' ? pill('ignored', 'bad') + `<br><span class="small muted">${esc(u.note)}</span>`
    : u.state === 'standby' ? pill('standby', '') + `<br><span class="small muted">${esc(u.note)}</span>`
    : pill('ok', 'ok');
  $('upBody').innerHTML = ups.map(u => `<tr><td>${esc(u.server)}<br>${u.nts ? '<span class="small" style="color:var(--ok)">🔒 NTS</span>' : '<span class="small muted">plain NTP</span>'}</td><td>${upState(u)}</td>
    <td>${u.ok ? u.offset_ms.toFixed(3) + ' ms' : ''}</td><td>${u.ok ? u.delay_ms.toFixed(2) + ' ms' : ''}</td><td>${u.ok ? u.stratum : ''}</td></tr>`).join('');
  const g = s.gps;
  const srcNote = data.settings.source === 'gps' ? pill('time source: GPS', 'ok')
    : '<span class="muted">time source is ' + esc(data.settings.source) + ' — choose <b>GPS receiver</b> in Settings to use it</span>';
  $('gpsSrcNote').innerHTML = srcNote; $('gpsSrcNote2').innerHTML = srcNote;
  $('gpsCard').classList.toggle('hide', data.settings.source !== 'gps' && !g.connected);
  $('srcCols').style.gridTemplateColumns = $('upCard').classList.contains('hide') || $('gpsCard').classList.contains('hide') ? 'minmax(0,1fr)' : '';
  renderGPSTab(g, s);
  $('gpsGrid').innerHTML = stat(g.connected ? pill('connected', 'ok') : pill('disconnected', 'bad'), 'gpsd ' + esc(g.addr)) +
    stat(['no fix', 'no fix', '2D fix', '3D fix'][g.mode] || g.mode, 'fix') + stat(g.satellites, 'satellites used') +
    stat(g.pps ? pill('PPS', 'ok') : pill('no PPS', 'warn'), 'pulse per second') +
    (g.error ? stat('<span style="color:var(--bad);font-size:14px">' + esc(g.error) + '</span>', 'error') : '');

  renderHealth();
  renderClients();
  renderSettingsLive();
  if (!gpsLoaded) { gpsLoaded = true; loadGPSDevices(); }
}

// ---- offset history (sparklines + chart) ----
let sparks = {}, sparkAt = 0;
async function loadSparks() {
  try { const j = await api('/api/admin/history'); sparks = j.sparks || {}; sparkAt = Date.now(); renderHealth(); } catch (_) {}
}
function spark(id) {
  const b = sparks[id];
  const W = 120, H = 26, M = H / 2;
  if (!b || !b.some(v => v !== null)) return `<svg width="${W}" height="${H}" aria-hidden="true"><line x1="0" y1="${M}" x2="${W}" y2="${M}" stroke="var(--line)" stroke-dasharray="2 3"/></svg>`;
  const lim = Math.max(1, ...b.filter(v => v !== null).map(v => Math.abs(v)));
  const sc = v => M - Math.sign(v) * Math.min(1, Math.log10(1 + Math.abs(v)) / Math.log10(1 + lim)) * (M - 2);
  const step = W / (b.length - 1);
  let d = '', pen = false, worst = 0;
  b.forEach((v, i) => {
    if (v === null) { pen = false; return; }
    d += (pen ? 'L' : 'M') + (i * step).toFixed(1) + ' ' + sc(v).toFixed(1);
    pen = true; worst = Math.max(worst, Math.abs(v));
  });
  const col = `var(--${offCls(worst)})`;
  return `<svg width="${W}" height="${H}" aria-label="worst ${fmtOff(worst)} in 24 hours"><line x1="0" y1="${M}" x2="${W}" y2="${M}" stroke="var(--line2)"/><path d="${d}" fill="none" stroke="${col}" stroke-width="1.5" stroke-linejoin="round"/></svg>`;
}
let histID = null, histHours = 24;
async function openHistory(id) {
  histID = id; histHours = 24;
  document.querySelectorAll('#histRange button').forEach(b => b.classList.toggle('on', b.dataset.h === '24'));
  $('histModal').classList.remove('hide');
  drawHistory();
}
document.querySelectorAll('#histRange button').forEach(b => b.onclick = () => {
  histHours = +b.dataset.h;
  document.querySelectorAll('#histRange button').forEach(x => x.classList.toggle('on', x === b));
  drawHistory();
});
$('histClose').onclick = () => $('histModal').classList.add('hide');
async function drawHistory() {
  const srv = histID === 'server';
  const c = srv ? null : data.clients.find(x => x.id === histID);
  $('histTitle').textContent = srv ? 'This server: correction to its reference' : (c ? c.name : '') + ': offset from the server';
  $('histNote').textContent = srv ? 'How far the server\'s clock was from its time source (GPS or internet) each minute. Small and steady is good.'
    : 'Server time minus this client\'s clock at each sync. Above the line: the client was behind; below: ahead. Gaps: no data (offline).';
  $('histChart').innerHTML = '<div class="muted small" style="height:280px">Loading…</div>';
  let j;
  try { j = await api('/api/admin/history?id=' + encodeURIComponent(histID) + '&h=' + histHours); } catch (e) { $('histChart').textContent = e.message; return; }
  const pts = j.points || [];
  const W = 820, H = 280, L = 64, R = 12, T = 10, B = 28;
  const t1 = j.now, t0 = t1 - histHours * 3600;
  if (!pts.length) { $('histChart').innerHTML = '<div class="muted" style="height:120px;display:flex;align-items:center;justify-content:center">No measurements in this period yet.</div>'; $('histStats').textContent = ''; return; }
  const vals = pts.map(p => p.o);
  let lim = Math.max(...vals.map(Math.abs)) * 1.15 || 1;
  const nice = [0.01, 0.02, 0.05, 0.1, 0.2, 0.5, 1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000];
  lim = nice.find(n => n >= lim) || lim;
  const x = t => L + (t - t0) / (t1 - t0) * (W - L - R);
  const y = v => T + (1 - (v + lim) / (2 * lim)) * (H - T - B);
  let g = `<svg viewBox="0 0 ${W} ${H}" style="width:100%;height:auto;display:block" role="img" aria-label="offset chart">`;
  for (const v of [lim, lim / 2, 0, -lim / 2, -lim]) {
    g += `<line x1="${L}" x2="${W - R}" y1="${y(v)}" y2="${y(v)}" stroke="${v === 0 ? 'var(--line2)' : 'var(--line)'}" ${v === 0 ? '' : 'stroke-dasharray="2 4"'}/>`;
    g += `<text x="${L - 8}" y="${y(v) + 4}" fill="var(--mut)" font-size="11" text-anchor="end">${v === 0 ? '0' : (v > 0 ? '+' : '−') + (Math.abs(v) >= 1000 ? Math.abs(v) / 1000 + ' s' : Math.abs(v) + ' ms')}</text>`;
  }
  const tickEvery = histHours <= 1 ? 600 : histHours <= 6 ? 3600 : 3 * 3600;
  for (let t = Math.ceil(t0 / tickEvery) * tickEvery; t <= t1; t += tickEvery) {
    const d = new Date(t * 1000);
    g += `<line x1="${x(t)}" x2="${x(t)}" y1="${T}" y2="${H - B}" stroke="var(--line)" stroke-dasharray="2 4"/>`;
    g += `<text x="${x(t)}" y="${H - 8}" fill="var(--mut)" font-size="11" text-anchor="middle">${h24 ? pad(d.getHours()) + ':' + pad(d.getMinutes()) : (d.getHours() % 12 || 12) + (d.getMinutes() ? ':' + pad(d.getMinutes()) : '') + (d.getHours() < 12 ? ' AM' : ' PM')}</text>`;
  }
  // limit band from the alert rule, if set
  const lm = alertCfg && alertCfg.drift ? alertCfg.drift_ms : 0;
  if (!srv && lm && lm < lim) g += `<rect x="${L}" width="${W - L - R}" y="${y(lm)}" height="${y(-lm) - y(lm)}" fill="#46c28a0d"/>` +
    `<text x="${W - R - 4}" y="${y(lm) - 4}" fill="var(--mut)" font-size="10" text-anchor="end">alert limit ±${lm} ms</text>`;
  const gap = Math.max(300, histHours * 3600 / 120);
  let d = '', prev = null;
  for (const p of pts) {
    d += (prev && p.t - prev.t <= gap ? 'L' : 'M') + x(p.t).toFixed(1) + ' ' + y(p.o).toFixed(1);
    prev = p;
  }
  g += `<path d="${d}" fill="none" stroke="var(--sig)" stroke-width="1.6" stroke-linejoin="round"/>`;
  if (pts.length < 200) for (const p of pts) g += `<circle cx="${x(p.t).toFixed(1)}" cy="${y(p.o).toFixed(1)}" r="2" fill="var(--sig)"><title>${new Date(p.t * 1000).toLocaleTimeString(undefined, {hour12: !h24})}: ${fmtOff(p.o)}</title></circle>`;
  $('histChart').innerHTML = g + '</svg>';
  const abs = vals.map(Math.abs).sort((a, b) => a - b);
  const mean = vals.reduce((a, b) => a + b, 0) / vals.length;
  $('histStats').textContent = `${pts.length} measurements. Typical (median) ${fmtOff(abs[Math.floor(abs.length / 2)]).replace('+', '±')}, worst ${fmtOff(abs[abs.length - 1]).replace('+', '±')}, average ${fmtOff(mean)}.`;
}
setInterval(() => { if (document.visibilityState === 'visible') loadSparks(); }, 60000);

// ---- alerts ----
let alertCfg = null;
const ALERT_FIELDS = [['a_offline', 'offline'], ['a_drift', 'drift'], ['a_unsynced', 'unsynced'], ['a_gps', 'gps_fix'], ['a_pending', 'pending'], ['a_relay', 'relay'], ['a_recovered', 'recovered']];
async function loadAlerts(fill) {
  let j;
  try { j = await api('/api/admin/alerts'); } catch (_) { return; }
  alertCfg = j.config;
  const c = j.config;
  if (fill) {
    $('a_ntfy').value = c.ntfy_url || ''; $('a_ntfyTok').value = ''; $('a_ntfyTok').placeholder = j.has_ntfy_token ? 'saved (leave empty to keep)' : '';
    $('a_to').value = c.email_to || ''; $('a_from').value = c.from || ''; $('a_host').value = c.smtp_host || '';
    $('a_port').value = c.smtp_port || 587; $('a_user').value = c.smtp_user || ''; $('a_pass').value = '';
    $('a_pass').placeholder = j.has_smtp_pass ? 'saved (leave empty to keep)' : '';
    for (const [id, k] of ALERT_FIELDS) $(id).checked = !!c[k];
    $('a_offlineMin').value = c.offline_min; $('a_driftMs').value = c.drift_ms; $('a_unsyncedMin').value = c.unsynced_min; $('a_gpsMin').value = c.gps_fix_min;
  }
  const lv = {problem: pill('problem', 'bad'), ok: pill('back to normal', 'ok'), test: pill('test', '')};
  $('a_log').innerHTML = (j.log || []).length ? j.log.slice(0, 30).map(e => `<tr><td class="small" style="white-space:nowrap">${new Date(e.at).toLocaleString(undefined, {hour12: !h24})}</td>
    <td>${lv[e.level] || ''} <b>${esc(e.subject)}</b><br><span class="small muted">${esc(e.text)}</span></td>
    <td class="small">${(e.sent || []).map(esc).join(', ') || '<span class="muted">not sent</span>'}${(e.errors || []).length ? '<br><span style="color:var(--bad)">' + e.errors.map(esc).join('<br>') + '</span>' : ''}</td></tr>`).join('')
    : '<tr><td colspan="3" class="muted">No alerts yet.</td></tr>';
  renderProblems(j.active || []);
}
function renderProblems(list) {
  const shown = list.filter(a => a.sent || a.kind === 'pending');
  $('problems').classList.toggle('hide', !shown.length);
  $('problems').innerHTML = shown.map(a => `<div class="problem ${a.kind === 'pending' ? 'w' : ''}"><b>${esc(a.subject)}</b><span>${esc(a.text)}</span><span class="since">since ${new Date(a.since).toLocaleTimeString(undefined, {hour12: !h24, hour: 'numeric', minute: '2-digit'})}</span></div>`).join('');
}
$('a_ntfyNew').onclick = () => {
  const r = new Uint8Array(12); crypto.getRandomValues(r);
  $('a_ntfy').value = 'https://ntfy.sh/advntp-' + [...r].map(b => 'abcdefghijkmnpqrstuvwxyz23456789'[b % 32]).join('');
};
function alertBody() {
  const b = {ntfy_url: $('a_ntfy').value, ntfy_token: $('a_ntfyTok').value, email_to: $('a_to').value, from: $('a_from').value,
    smtp_host: $('a_host').value, smtp_port: parseInt($('a_port').value) || 587, smtp_user: $('a_user').value, smtp_pass: $('a_pass').value,
    offline_min: parseInt($('a_offlineMin').value) || 10, drift_ms: parseFloat($('a_driftMs').value) || 100,
    unsynced_min: parseInt($('a_unsyncedMin').value) || 5, gps_fix_min: parseInt($('a_gpsMin').value) || 5};
  for (const [id, k] of ALERT_FIELDS) b[k] = $(id).checked;
  return b;
}
$('alertForm').onsubmit = async e => {
  e.preventDefault();
  try { await api('/api/admin/alerts', alertBody()); $('a_msg').innerHTML = pill('saved', 'ok'); loadAlerts(true); }
  catch (err) { $('a_msg').innerHTML = pill('error', 'bad') + ' ' + esc(err.message); }
};
$('a_test').onclick = async () => {
  $('a_msg').textContent = 'Sending…';
  try {
    await api('/api/admin/alerts', alertBody());
    const r = await api('/api/admin/alerts/test', {});
    $('a_msg').innerHTML = ((r.sent || []).length ? pill('sent by ' + r.sent.join(' and '), 'ok') : '') +
      ((r.errors || []).length ? ' ' + pill('failed', 'bad') + ' ' + esc(r.errors.join('; ')) : '');
    loadAlerts(true);
  } catch (err) { $('a_msg').innerHTML = pill('error', 'bad') + ' ' + esc(err.message); }
};
setInterval(() => { if (document.visibilityState === 'visible') loadAlerts(false); }, 30000);

// ---- relay: which networks it serves ----
let relayID = null;
function relayNetsOpen(id) {
  const c = data.clients.find(x => x.id === id); if (!c) return;
  const x = (c.report && c.report.relay) || {};
  const chosen = c.relay_nets || [];
  const all = [...new Set([...(x.networks || []), ...chosen])].sort();
  relayID = id;
  $('relayName').textContent = c.name;
  $('relayNets').innerHTML = all.length ? all.map(n => `<label class="check"><input type="checkbox" value="${esc(n)}" ${chosen.includes(n) ? 'checked' : ''}> <span class="mono">${esc(n)}</span>` +
    ((x.networks || []).includes(n) ? '' : ' <span class="small muted">(not on the relay right now)</span>') + '</label>').join('')
    : '<span class="muted small">The relay hasn\'t reported its networks yet — try again in a minute.</span>';
  $('relayMsg').textContent = chosen.length ? '' : 'Now: serving all of its networks.';
  $('relayModal').classList.remove('hide');
}
$('relayCancel').onclick = () => $('relayModal').classList.add('hide');
$('relayForm').onsubmit = async e => {
  e.preventDefault();
  const nets = [...$('relayNets').querySelectorAll('input:checked')].map(i => i.value);
  try {
    await api('/api/admin/relays/' + encodeURIComponent(relayID) + '/networks', {networks: nets});
    $('relayModal').classList.add('hide');
    load();
  } catch (err) { $('relayMsg').textContent = err.message; }
};

// ---- GPS tab ----
const gnssCol = {GPS: '#4cc2ff', GLONASS: '#f0883e', Galileo: '#a371f7', BeiDou: '#f778ba', QZSS: '#3fb950', SBAS: '#8b98a8'};
const snrCol = v => v >= 35 ? 'var(--ok)' : v >= 25 ? 'var(--warn)' : 'var(--bad)';
const fmtDur = sec => sec < 90 ? Math.round(sec) + ' s' : sec < 5400 ? Math.round(sec / 60) + ' min' : sec < 172800 ? (sec / 3600).toFixed(1) + ' h' : (sec / 86400).toFixed(1) + ' days';
function skySVG(sats) {
  const W = 300, C = 150, R = 128;
  let o = `<svg viewBox="0 0 ${W} ${W}" style="width:100%;max-width:340px;display:block;margin:auto" role="img" aria-label="Sky view of satellites">`;
  for (const el of [0, 30, 60]) o += `<circle cx="${C}" cy="${C}" r="${R * (90 - el) / 90}" fill="none" stroke="var(--line)"/>`;
  o += `<line x1="${C}" y1="${C - R}" x2="${C}" y2="${C + R}" stroke="var(--line)"/><line x1="${C - R}" y1="${C}" x2="${C + R}" y2="${C}" stroke="var(--line)"/>`;
  for (const [t, x, y] of [['N', C, 14], ['S', C, W - 4], ['E', W - 8, C + 4], ['W', 8, C + 4]])
    o += `<text x="${x}" y="${y}" fill="var(--mut)" font-size="12" text-anchor="middle">${t}</text>`;
  for (const el of [30, 60]) o += `<text x="${C + 3}" y="${C - R * (90 - el) / 90 + 11}" fill="var(--mut)" font-size="9">${el}°</text>`;
  for (const s of sats) {
    if (s.el < 0 || (s.el === 0 && s.az === 0)) continue;
    const r = R * (90 - s.el) / 90, a = s.az * Math.PI / 180;
    const x = C + r * Math.sin(a), y = C - r * Math.cos(a), col = snrCol(s.snr);
    o += `<g><title>${esc(s.gnss)} ${s.prn} · ${s.snr} dB-Hz · elev ${s.el}° az ${s.az}°${s.used ? ' · used' : ''}</title>` +
      `<circle cx="${x.toFixed(1)}" cy="${y.toFixed(1)}" r="7" fill="${s.used ? col : 'none'}" stroke="${col}" stroke-width="2"/>` +
      `<text x="${x.toFixed(1)}" y="${(y - 10).toFixed(1)}" fill="${gnssCol[s.gnss] || 'var(--txt)'}" font-size="9" text-anchor="middle">${s.prn}</text></g>`;
  }
  return o + '</svg>';
}
function renderGPSTab(g, s) {
  const none = !g.connected;
  $('gpsNone').classList.toggle('hide', !none);
  $('gpsDetail').classList.toggle('hide', none);
  if (none) {
    $('gpsNoneMsg').innerHTML = 'Not connected to gpsd (' + esc(g.addr || '127.0.0.1:2947') + ')' + (g.error ? ': ' + esc(g.error) : '') +
      '. Plug in the GPS, pick it above and click <b>Use this</b>.';
    return;
  }
  const now = Date.now();
  const fixName = ['no fix', 'no fix', '2D fix', '3D fix'][g.mode] || ('mode ' + g.mode);
  const hasFix = g.mode >= 2;
  const dop = v => v ? v.toFixed(1) + (v < 2 ? ' · excellent' : v < 5 ? ' · good' : v < 10 ? ' · fair' : ' · poor') : '—';
  $('gpsFix').innerHTML =
    stat(hasFix ? pill(fixName, 'ok') : pill(fixName, 'bad'), hasFix && !zero(g.fix_since) ? 'held for ' + fmtDur((now - new Date(g.fix_since)) / 1000) : 'fix') +
    stat(`${g.satellites} <small class="muted">/ ${g.visible || (g.sats || []).length}</small>`, 'satellites used / seen') +
    stat(dop(g.hdop), 'HDOP (horizontal geometry)') + stat(dop(g.pdop), 'PDOP (3D geometry)') +
    stat(g.eph ? '±' + g.eph.toFixed(1) + ' m' : '—', 'estimated position error') +
    stat(hasFix ? `<span style="font-size:15px">${g.lat.toFixed(6)}, ${g.lon.toFixed(6)}</span>` : '—', 'latitude, longitude') +
    stat(hasFix && g.mode === 3 ? Math.round(g.alt) + ' m' : '—', 'altitude (above sea level)') +
    stat(zero(g.last_fix_at) ? '<span class="muted">never</span>' : ago(g.last_fix_at), 'last good fix') +
    ((g.devices || []).length ? stat('<span class="mono" style="font-size:12px;word-break:break-word">' + esc(g.devices.map(d => d.path + (d.driver ? ' · ' + d.driver : '') + (d.bps ? ' · ' + d.bps + ' bps' : '')).join(', ')) + '</span>', 'receiver (gpsd)') : '');
  const ppsOk = g.pps_count > 0;
  const jit = g.pps_jitter_us, jitCls = jit < 5 ? 'ok' : jit < 50 ? 'warn' : 'bad';
  const used = s.active === 'gps' ? (s.refid || 'GPS') : '';
  $('gpsTiming').innerHTML =
    stat(ppsOk ? pill(g.pps_count + ' pulses / min', g.pps_count >= 55 ? 'ok' : 'warn') : pill('no PPS', 'warn'), 'PPS signal') +
    stat(ppsOk ? (g.pps_offset_us >= 0 ? '+' : '−') + Math.abs(g.pps_offset_us).toFixed(1) + ' µs' : '—', 'PPS vs server clock (avg)') +
    stat(ppsOk ? `<span class="pill ${jitCls}">±${jit.toFixed(1)} µs</span>` : '—', 'PPS jitter') +
    stat(g.serial_samples ? fmtOff(g.serial_offset_ms) : '—', 'serial (NMEA) time vs clock') +
    stat(used ? pill(used, 'ok') : '<span class="muted">not in use</span>', 'what the server uses now') +
    stat(hasFix ? pill('locked', 'ok') : (zero(g.last_fix_at) ? '—' : pill('no fix for ' + fmtDur((now - new Date(g.last_fix_at)) / 1000), 'bad')), 'holdover');
  const sats = (g.sats || []).slice().sort((a, b) => (b.used - a.used) || (b.snr - a.snr));
  $('gpsSky').innerHTML = skySVG(sats);
  const by = {};
  for (const x of sats) by[x.gnss] = (by[x.gnss] || 0) + 1;
  $('gpsSatSum').textContent = Object.entries(by).map(([k, v]) => v + ' ' + k).join(' · ');
  $('gpsSatBody').innerHTML = sats.length ? sats.map(x => `<tr><td class="mono">${x.prn}</td>
    <td><span style="color:${gnssCol[x.gnss] || 'var(--txt)'}">●</span> ${esc(x.gnss)}</td>
    <td><span style="display:inline-block;width:${Math.min(60, x.snr * 1.2)}px;height:8px;border-radius:4px;background:${snrCol(x.snr)};vertical-align:middle"></span> <span class="small" style="white-space:nowrap">${x.snr} dB-Hz</span></td>
    <td>${x.el}°</td><td>${x.az}°</td><td>${x.used ? pill('used', 'ok') : '<span class="muted small">seen</span>'}</td></tr>`).join('')
    : '<tr><td colspan="6" class="muted">No satellites reported yet — give the GPS a clear view of the sky.</td></tr>';
}

// ---- GPS receiver picker (GPS tab + Settings) ----
// One list fills both dropdowns: "None" = don't use GPS, then every receiver
// found (USB GPS units first, by name), then PPS devices in their own list.
let gpsLoaded = false, gpsPoll = null, gpsInfo = null;
function gpsApplyMsg(a) {
  if (!a) return '';
  const when = ago(a.at);
  if (a.state === 'queued') return pill('applying…', 'warn') + ' ' + esc(a.message) +
    ((Date.now() - new Date(a.at)) > 30000 ? ' — nothing has picked it up yet; the server needs the 1.0.7 update to finish installing' : '');
  if (a.state === 'failed') return pill('failed', 'bad') + ' ' + esc(a.message) + ` <span class="muted">(${when})</span>`;
  return pill('applied', 'ok') + ' ' + esc(a.message) + ` <span class="muted">(${when})</span>`;
}
// The receiver in use: the configured device when GPS is the time source, else none.
function gpsCurrent() {
  if (!gpsInfo || !data || data.settings.source !== 'gps') return {dev: '', pps: ''};
  let conf = gpsInfo.configured || [];
  const a = gpsInfo.apply; // a change still being applied wins
  if (a && a.state === 'queued') conf = a.device ? [a.device, a.pps].filter(Boolean) : [];
  const dev = conf.find(c => !c.startsWith('/dev/pps')) || (conf.length ? '' : 'auto');
  return {dev, pps: conf.find(c => c.startsWith('/dev/pps')) || ''};
}
function gpsFillSelects() {
  const j = gpsInfo; if (!j) return;
  const conf = (j.apply && j.apply.state === 'queued') ? [j.apply.device, j.apply.pps].filter(Boolean) : (j.configured || []);
  const inUse = d => conf.includes(d.path) || conf.includes(d.real);
  const serial = (j.devices || []).filter(d => d.kind === 'serial');
  const usb = serial.filter(d => d.label.includes('(USB)')), other = serial.filter(d => !d.label.includes('(USB)'));
  const pps = (j.devices || []).filter(d => d.kind === 'pps');
  const cur = gpsCurrent();
  const tag = d => (data.settings.source === 'gps' && inUse(d)) ? ' — in use' : '';
  let o = '<option value="">None — don\'t use GPS</option>';
  if (usb.length) o += '<optgroup label="USB GPS receivers">' + usb.map(d => `<option value="${esc(d.path)}">${esc(d.label.replace(' (USB)', ''))}${tag(d)}</option>`).join('') + '</optgroup>';
  if (other.length) o += '<optgroup label="Serial / GPIO ports">' + other.map(d => `<option value="${esc(d.path)}">${esc(d.label)}${tag(d)}</option>`).join('') + '</optgroup>';
  o += '<option value="auto">Any USB GPS (gpsd finds it)' + (cur.dev === 'auto' ? ' — in use' : '') + '</option>';
  if (cur.dev && cur.dev !== 'auto' && !serial.some(inUse)) o += `<option value="${esc(cur.dev)}">${esc(cur.dev)} — not plugged in right now</option>`;
  let po = '<option value="">No PPS</option>' + pps.map(d => `<option value="${esc(d.path)}">${esc(d.label)}</option>`).join('');
  if (cur.pps && !pps.some(inUse)) po += `<option value="${esc(cur.pps)}">${esc(cur.pps)} — not found</option>`;
  const devVal = cur.dev && serial.find(inUse) ? serial.find(inUse).path : cur.dev;
  for (const [ds, ps] of [['gpsDev', 'gpsPPS'], ['s_gpsDev', 's_gpsPPS']]) {
    // keep what the admin picked but hasn't applied yet (Refresh shouldn't undo it)
    const keepD = $(ds).options.length ? $(ds).value : null, keepP = $(ps).options.length ? $(ps).value : null;
    $(ds).innerHTML = o; $(ds).value = devVal;
    if (keepD !== null && [...$(ds).options].some(x => x.value === keepD)) $(ds).value = keepD;
    $(ps).innerHTML = po; $(ps).value = cur.pps;
    if (keepP !== null && [...$(ps).options].some(x => x.value === keepP)) $(ps).value = keepP;
  }
  let msg = usb.length ? `Found ${usb.length} USB GPS receiver${usb.length > 1 ? 's' : ''}.`
    : serial.length ? 'No USB GPS found (only serial ports) — plug it in, then click Refresh.'
    : 'No GPS found — plug it in, then click Refresh.';
  if (!j.gpsd_installed) msg = pill('gpsd missing', 'bad') + ' install the 1.0.7 server update to add the GPS tools. ' + msg;
  const busy = (j.gpsd_devices || []).filter(d => d.active).map(d => d.path + (d.driver ? ' (' + d.driver + ')' : ''));
  if (busy.length) msg += ' gpsd is reading: <span class="mono">' + esc(busy.join(', ')) + '</span>.';
  const full = (j.apply ? gpsApplyMsg(j.apply) + '<br>' : '') + msg;
  $('gpsMsg').innerHTML = full; $('s_gpsMsg').innerHTML = full;
}
async function loadGPSDevices() {
  $('gpsRefresh').disabled = $('s_gpsRefresh').disabled = true;
  try {
    gpsInfo = await api('/api/admin/gps/devices');
    gpsFillSelects();
    clearTimeout(gpsPoll);
    if (gpsInfo.apply && gpsInfo.apply.state === 'queued') gpsPoll = setTimeout(loadGPSDevices, 2000);
  } catch (e) {
    if (e.message !== 'login') $('gpsMsg').innerHTML = $('s_gpsMsg').innerHTML = pill('error', 'bad') + ' ' + esc(e.message);
  } finally { $('gpsRefresh').disabled = $('s_gpsRefresh').disabled = false; }
}
// after saving: show what is now in use (drop the kept picks)
function reloadGPS() {
  for (const id of ['gpsDev', 'gpsPPS', 's_gpsDev', 's_gpsPPS']) $(id).innerHTML = '';
  return loadGPSDevices();
}
$('gpsRefresh').onclick = loadGPSDevices;
$('s_gpsRefresh').onclick = loadGPSDevices;
// Point gpsd at the chosen receiver (if it changed). Returns the time source to use.
async function gpsApplyChoice(dev, pps) {
  if (!dev) return null; // None
  const cur = gpsCurrent();
  const conf = (gpsInfo && gpsInfo.configured) || [];
  const want = dev === 'auto' ? [] : [dev, pps].filter(Boolean);
  const same = want.length === conf.length && want.every(w => conf.includes(w) ||
    ((gpsInfo.devices || []).some(d => d.path === w && conf.includes(d.real))));
  if (!(same && (dev !== 'auto' || conf.length === 0))) {
    await api('/api/admin/gps/device', {device: dev === 'auto' ? '' : dev, pps: dev === 'auto' ? '' : pps});
    gpsPoll = setTimeout(loadGPSDevices, 1500);
  }
  return 'gps';
}
// Dashboard: "Use this"
$('gpsUse').onclick = async () => {
  const dev = $('gpsDev').value, pps = $('gpsPPS').value;
  const what = dev ? $('gpsDev').selectedOptions[0].textContent.replace(' — in use', '') : 'None (no GPS — use the internet servers)';
  if (!confirm(`GPS receiver: ${what}${dev && pps ? '\nPPS: ' + pps : ''}\n\n` + (dev ? 'The server switches to GPS time (gpsd restarts, GPS pauses a few seconds).' : 'The server switches to the internet time servers.'))) return;
  try {
    const src = (await gpsApplyChoice(dev, pps)) || (data.settings.source === 'gps' ? 'internet' : data.settings.source);
    if (src !== data.settings.source) await api('/api/admin/settings', {...data.settings, source: src});
    $('gpsMsg').innerHTML = pill('saved', 'ok') + (dev ? ' applying…' : ' GPS off');
    setTimeout(load, 1500);
    setTimeout(() => { reloadGPS(); }, 2500);
  } catch (e) { $('gpsMsg').innerHTML = pill('error', 'bad') + ' ' + esc(e.message); }
};
// Settings: the dropdown and the "GPS receiver" time source follow each other
$('s_gpsDev').onchange = () => {
  const r = document.querySelector('input[name=src][value=gps]');
  if ($('s_gpsDev').value) r.checked = true;
  else if (r.checked) document.querySelector('input[name=src][value=internet]').checked = true;
  srcChanged();
};

function runsAs(c) {
  if (c.manual) return pill('added by hand', '');
  const r = c.report; if (!r) return '<span class="muted">—</span>';
  if (r.mode === 'system') return pill('system time client', 'ok') + (r.set_clock ? '' : ' <span class="muted small">(not setting clock)</span>');
  if (r.mode === 'relay') {
    const x = r.relay || {};
    const state = x.error ? pill('relay, not serving', 'bad') : !x.serving ? pill('relay, starting', 'warn')
      : !x.synced ? pill('relay, waiting for sync', 'warn') : pill('relay', 'ok');
    const served = x.served || x.networks || [];
    const nets = served.join(', ') || 'no network';
    const pending = (c.relay_nets || []).length && (c.relay_nets.join() !== (x.served || []).join()) ? ' <span class="small" style="color:var(--warn)">(change on its way)</span>' : '';
    return state + `<div class="small muted" title="${esc(x.error || '')}">${x.error ? esc(x.error) :
      `serving ${x.devices || 0} device${x.devices === 1 ? '' : 's'} on <b>${esc(nets)}</b>, ${x.requests || 0} requests` +
      (x.refused ? `, ${x.refused} refused from outside` : '')}${pending}
      <br><a href="#" data-go="relayNetsOpen" data-arg="${esc(c.id)}">Choose networks</a></div>`;
  }
  return pill(r.mode === 'cli' ? 'command line' : 'app only', '') + (r.set_clock ? '' : ' <span class="muted small">(shows time only)</span>');
}

function renderHealth() {
  const cl = data.clients.filter(c => c.status === 'approved');
  const alive = cl.filter(c => c.alive).length;
  const pend = data.clients.filter(c => c.status === 'pending').length;
  const off = cl.length - alive;
  $('cliSummary').innerHTML = `<span><b>${alive}</b> alive</span>` + `<span class="${off ? 'x' : ''}"><b>${off}</b> offline</span>` +
    (pend ? `<a href="#" class="w" data-go="showTab" data-arg="clients"><b>${pend}</b> waiting for approval</a>` : '');
  $('healthBody').innerHTML = cl.length ? cl.map(c => {
    const r = c.report;
    const dc = c.alive ? 'ok' : zero(c.last_heard) ? '' : 'bad';
    const off = r && !zero(r.last_sync) ? gauge(r.offset_ms) : '<span class="muted">—</span>';
    const clock = r && !zero(r.last_sync) ? `<span class="clk" data-off="${r.offset_ms}">--:--:--</span>` : '<span class="muted">—</span>';
    const sub = [(r && r.hostname) || c.hostname || c.notes, r && r.version].filter(Boolean).map(esc).join(', ');
    return `<tr><td class="clientname"><span title="${c.alive ? 'alive' : 'offline'}">${dot(dc)}</span> <b>${esc(c.name)}</b><br><span class="muted small">${sub}</span>${r && r.error ? '<br><span class="small" style="color:var(--warn)">' + esc(r.error) + '</span>' : ''}</td>
      <td>${clock}</td><td>${off}</td><td><button type="button" class="sparkbtn" data-go="openHistory" data-arg="${esc(c.id)}" title="Show ${esc(c.name)}'s offset over time">${spark(c.id)}</button></td><td>${r ? ago(r.last_sync) : '<span class="muted">—</span>'}</td>
      <td><span style="color:${c.alive ? 'var(--txt)' : zero(c.last_heard) ? 'var(--mut)' : 'var(--bad)'}">${ago(c.last_heard)}</span>${c.alive ? '' : '<br><span class="small" style="color:var(--bad)">offline</span>'}</td>
      <td>${runsAs(c)}</td><td class="small muted">${esc(c.last_ip || c.request_ip)}</td></tr>`;
  }).join('') : '<tr><td colspan="8" class="muted">No clients yet. Approve one on the Clients tab once it asks to register.</td></tr>';
  tickClocks();
}

// 24-hour (military) or 12-hour AM/PM clocks; remembered in this browser
let h24 = true;
try { h24 = localStorage.getItem('advntp.h24') !== '0'; } catch (_) {}
$('h24').checked = h24;
$('h24').onchange = () => {
  h24 = $('h24').checked;
  try { localStorage.setItem('advntp.h24', h24 ? '1' : '0'); } catch (_) {}
  tickClocks();
};
function fmtClock(d) {
  const rest = `${pad(d.getMinutes())}:${pad(d.getSeconds())}.${pad(d.getMilliseconds(), 3).slice(0, 1)}`;
  if (h24) return `${pad(d.getHours())}:${rest}`;
  const h = d.getHours();
  return `${h % 12 || 12}:${rest} ${h < 12 ? 'AM' : 'PM'}`;
}
// offset gauge: centred on zero, log scale to ±1 s (positive = client behind)
function gauge(ms) {
  const cls = offCls(ms), f = Math.min(1, Math.log10(1 + Math.abs(ms)) / 3) * 50;
  const pos = ms >= 0 ? `left:50%;width:${f}%` : `right:50%;width:${f}%`;
  return `<span class="gauge ${cls}" title="${ms >= 0 ? 'client behind the server' : 'client ahead of the server'}"><span class="v">${fmtOff(ms)}</span><span class="bar"><i style="${pos}"></i></span></span>`;
}
const fmtUp = s => s < 3600 ? Math.floor(s / 60) + ' min' : s < 86400 ? Math.floor(s / 3600) + ' h ' + Math.floor(s % 3600 / 60) + ' min' : Math.floor(s / 86400) + ' d ' + Math.floor(s % 86400 / 3600) + ' h';
function renderMaster(s, st) {
  const ref = s.active === 'gps' ? (s.refid === 'PPS' ? 'GPS with PPS' : 'GPS') : s.active === 'local' ? 'this server\'s own clock'
    : s.active ? 'internet time (' + esc(s.refid || '?') + ')' : '';
  $('mLamp').className = 'lamp ' + (s.synced ? 'ok' : 'bad');
  $('mLock').innerHTML = s.synced ? `Locked to <b>${ref}</b>, stratum ${s.stratum}` : '<b>Not synchronized</b>, clients are told not to trust this server yet';
  const rate = st.served + st.rejected;
  $('mFacts').innerHTML =
    `<div><span>Correction to the reference</span><b>${(s.offset_ms >= 0 ? '+' : '−') + Math.abs(s.offset_ms).toFixed(3)} ms</b></div>` +
    `<div><span>Last sync</span><b class="${zero(s.last_sync) ? 'badc' : ''}">${zero(s.last_sync) ? 'never' : ago(s.last_sync)}</b></div>` +
    `<div><span>Time requests answered</span><b>${st.served.toLocaleString()}</b></div>` +
    `<div><span>Requests refused</span><b class="${st.rejected ? 'badc' : ''}">${st.rejected.toLocaleString()}</b></div>` +
    `<div><span>Uptime</span><b>${fmtUp(data.uptime_s)}</b></div>` +
    `<div><span>Clients alive</span><b>${data.clients.filter(c => c.alive).length} of ${data.clients.filter(c => c.status === 'approved').length}</b></div>`;
  $('mFault').classList.toggle('hide', !s.last_error);
  $('mFault').textContent = s.last_error ? 'Last error: ' + s.last_error : '';
}
const tz = (() => { try { return Intl.DateTimeFormat().resolvedOptions().timeZone; } catch (_) { return ''; } })();
function tickMaster(now) {
  const d = new Date(now);
  const tenth = Math.floor(d.getMilliseconds() / 100);
  const h = d.getHours();
  $('mTime').innerHTML = (h24 ? pad(h) : String(h % 12 || 12)) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds()) +
    `<small>.${tenth}</small>` + (h24 ? '' : `<span class="ampm">${h < 12 ? 'AM' : 'PM'}</span>`);
  $('mDate').innerHTML = `<b>${d.toLocaleDateString(undefined, {weekday: 'long', day: 'numeric', month: 'long', year: 'numeric'})}</b>${tz ? ', ' + esc(tz.replace(/_/g, ' ')) : ''}`;
  $('mUTC').textContent = 'UTC ' + pad(d.getUTCHours()) + ':' + pad(d.getUTCMinutes()) + ':' + pad(d.getUTCSeconds());
}
// the amber bar sweeps across each second (smooth unless reduced motion is asked for)
const calm = window.matchMedia && matchMedia('(prefers-reduced-motion: reduce)').matches;
function sweep() {
  const ms = (Date.now() + srvSkew) % 1000;
  $('mTick').style.width = (calm ? Math.floor(ms / 250) * 25 : ms / 10) + '%';
  requestAnimationFrame(sweep);
}
requestAnimationFrame(sweep);
function tickClocks() {
  const now = Date.now() + srvSkew;
  tickMaster(now);
  document.querySelectorAll('.clk').forEach(el => {
    el.textContent = fmtClock(new Date(now - parseFloat(el.dataset.off)));
  });
}
setInterval(tickClocks, 100);

function keyState(c, retired) {
  const k = c.key, o = c.old_key;
  if (!k) return '';
  if (retired.has(k.master)) return pill('master retired — register again', 'bad');
  if (o) return `${pill('new key waiting for pickup', 'warn')}<br><span class="muted small">old key ${o.key_id} still works</span> <button class="sm" data-a="stop-old-key" data-id="${c.id}">Stop old key</button>`;
  if (!c.delivered) return pill(c.manual ? 'not used yet' : 'being delivered', 'warn');
  return pill('in use', 'ok');
}

function updCell(c) {
  if (c.manual) return '<span class="muted small">—</span>';
  const r = c.report || {}, j = (data.jobs || {})[c.id];
  let h = r.version ? `<span class="mono small">${esc(r.version)}</span>` : '<span class="muted small">unknown</span>';
  if (j) {
    const what = j.kind === 'reboot' ? 'reboot' : 'update to ' + j.version;
    h += '<br>' + (zero(j.sent) ? pill(what + ' queued', 'warn') + ' <span class="muted small">next check-in</span>' : pill(j.kind === 'reboot' ? 'rebooting…' : 'updating…', 'warn'));
  } else if (r.update_state === 'failed') {
    h += '<br>' + pill('update failed', 'bad');
  } else if (r.update_state === 'rebooting') {
    h += '<br>' + pill('rebooting', 'warn');
  }
  if (r.reboot_needed) h += '<br>' + pill('reboot needed', 'warn');
  if (r.update_msg && (!j || !zero(j.sent))) h += `<br><span class="small" style="color:var(${r.update_state === 'failed' ? '--bad' : '--muted, #888'})">${esc(r.update_msg)}</span>`;
  if (!(r.caps || []).includes('update')) h += '<br><span class="muted small" title="Pushed updates need the system time client on Linux or Windows (1.0.2+) or Mac (1.1.0+)">updates by hand</span>';
  return h;
}

function renderClients() {
  const pend = data.clients.filter(c => c.status === 'pending');
  $('pendBadge').textContent = pend.length; $('pendBadge').classList.toggle('hide', !pend.length);
  $('pendEmpty').classList.toggle('hide', pend.length > 0);
  $('pendTable').classList.toggle('hide', !pend.length);
  $('pendBody').innerHTML = pend.map(c => `<tr><td><b>${esc(c.name)}</b>${c.old_client ? '<br>' + pill('old client — update it and register again', 'bad') : ''}</td>
    <td>${esc(c.hostname)}<br><span class="muted small">${esc(c.os)}</span></td>
    <td class="mono small">${c.macs.map(esc).join('<br>') || '<span class="muted">none sent</span>'}</td>
    <td class="mono small">${esc(c.request_ip)}</td><td>${ago(c.created_at)}</td>
    <td><div class="actions">${c.old_client ? '' : `<button class="sm ok" data-a="approve" data-id="${c.id}">Approve</button>`}<button class="sm bad" data-a="block" data-id="${c.id}">Block</button></div></td></tr>`).join('');

  const retired = new Set((data.masters || []).filter(m => m.retired).map(m => m.version));
  const reg = data.clients.filter(c => c.status === 'approved');
  for (const id of [...selected]) if (!reg.some(c => c.id === id)) selected.delete(id);
  $('rekeySel').disabled = selected.size === 0;
  $('rekeySel').textContent = selected.size ? `New key for ${selected.size} selected` : 'New key for selected';
  $('updSel').disabled = $('rebootSel').disabled = selected.size === 0;
  $('cliBody').innerHTML = reg.length ? reg.map(c => {
    const k = c.key;
    const weak = k && ['SHA1', 'MD5'].includes(k.type) ? ' ' + pill('weak', 'bad') : '';
    return `<tr><td><input type="checkbox" class="ksel" data-id="${c.id}" ${selected.has(c.id) ? 'checked' : ''}></td>
      <td>${dot(c.alive ? 'ok' : zero(c.last_heard) ? '' : 'bad')}</td>
      <td><b>${esc(c.name)}</b>${c.manual ? ' ' + pill('by hand', '') : ''}<br><span class="muted small">${esc(c.hostname || c.notes)}</span></td>
      <td>${updCell(c)}</td>
      <td class="mono small">${esc(c.last_ip || c.request_ip)}${c.macs.length ? '<br>' + c.macs.map(esc).join('<br>') : ''}</td>
      <td>${k ? `<span class="mono">${k.key_id}</span><br><span class="small">${algName(k.type)}${k.legacy ? ' ' + pill('legacy', 'warn') : ''}${weak} · ${k.legacy ? 'old key' : 'master v' + k.master} · ${ago(k.issued)}</span>` : ''}</td>
      <td>${keyState(c, retired)}</td>
      <td><div class="actions">${c.manual ? `<button class="sm" data-a="key" data-id="${c.id}">Show key</button>` : ''}<button class="sm bad" data-a="block" data-id="${c.id}">Block</button><button class="sm bad" data-a="delete" data-id="${c.id}">Delete</button></div></td></tr>`;
  }).join('') : '<tr><td colspan="8" class="muted">No registered clients yet.</td></tr>';

  const ms = data.masters || [];
  $('mkBody').innerHTML = ms.map(m => {
    if (m.version === 0) return `<tr><td>—</td><td class="muted">before v0.4</td><td>${pill('legacy keys', 'warn')}</td><td>${m.devices}</td>
      <td><div class="actions"><button class="sm" data-k="move" data-v="0">Move clients to active master</button></div></td></tr>`;
    const st = m.retired ? pill('retired', 'bad') : m.active ? pill('active', 'ok') : pill('old', '');
    return `<tr><td><b>v${m.version}</b></td><td>${ago(m.created)}</td><td>${st}</td><td>${m.retired ? '—' : m.devices}</td>
      <td><div class="actions">${!m.active && !m.retired && m.devices ? `<button class="sm" data-k="move" data-v="${m.version}">Move clients to active master</button>` : ''}
      ${!m.active && !m.retired ? `<button class="sm bad" data-k="retire" data-v="${m.version}" data-n="${m.devices}">Retire</button>` : ''}</div></td></tr>`;
  }).join('');

  const blk = data.clients.filter(c => c.status === 'blocked');
  $('blkBody').innerHTML = blk.length ? blk.map(c => `<tr><td><b>${esc(c.name)}</b><br><span class="muted small">${esc(c.hostname)}</span></td>
    <td class="mono small">${c.macs.map(esc).join('<br>') || '<span class="muted">none known</span>'}</td><td>${ago(c.created_at)}</td>
    <td><div class="actions"><button class="sm" data-a="unblock" data-id="${c.id}">Unblock</button><button class="sm bad" data-a="delete" data-id="${c.id}">Delete</button></div></td></tr>`).join('')
    : '<tr><td colspan="4" class="muted">No blocked clients.</td></tr>';
  const macs = data.blocked_macs || [];
  $('macBody').innerHTML = macs.length ? macs.map(m => `<tr><td class="mono">${esc(m.mac)}</td><td>${esc(m.name)}</td><td>${ago(m.blocked_at)}</td>
    <td><button class="sm" data-m="${esc(m.mac)}">Unblock</button></td></tr>`).join('') : '<tr><td colspan="4" class="muted">None.</td></tr>';

  const rej = data.rejected;
  $('rejBody').innerHTML = rej.length ? rej.map(r => `<tr><td class="mono">${esc(r.ip)}</td><td>${esc(r.reason)}</td><td class="mono">${r.key_id || ''}</td><td>${r.count}</td><td>${ago(r.last_seen)}</td></tr>`).join('')
    : '<tr><td colspan="5" class="muted">Nothing refused.</td></tr>';
}

function renderSettingsLive() {
  $('userBody').innerHTML = (data.users || []).map(u => `<tr><td><b>${esc(u.username)}</b>${u.username === data.me ? ' ' + pill('you', '') : ''}</td>
    <td>${u.role === 'admin' ? pill('admin', 'ok') : pill('installer', '')}</td><td>${ago(u.created)}</td><td>${ago(u.last_login)}</td>
    <td><div class="actions">${u.username !== data.me ? `<button class="sm" data-u="password" data-n="${esc(u.username)}">Reset password</button><button class="sm bad" data-u="delete" data-n="${esc(u.username)}">Delete</button>` : ''}</div></td></tr>`).join('');
  const up = data.update || {};
  $('updCur').textContent = up.current || data.version;
  $('updKeyWarn').classList.toggle('hide', up.key_ok !== false);
  if (!updBusy) showUpdStatus(up);
  if (!cupdBusy) showClientUpd();
}
function showClientUpd() {
  const i = data.client_update;
  $('cupdStatus').innerHTML = i ? `✅ Ready to push: <b class="mono">${esc(i.version)}</b> for ${i.platforms.map(esc).join(', ')} <span class="muted">(uploaded ${ago(i.at)} by ${esc(i.by)})</span>${i.notes ? '<br>' + esc(i.notes) : ''}
    <br><a href="#" data-go="showTab" data-arg="clients">→ Clients page: tick clients, then Update selected</a>` : '<span class="muted">No client update uploaded yet.</span>';
}

// ---------------- clients actions ----------------
document.addEventListener('change', e => {
  if (!e.target.classList.contains('ksel')) return;
  e.target.checked ? selected.add(e.target.dataset.id) : selected.delete(e.target.dataset.id);
  renderClients();
});
$('selAll').onclick = () => {
  const reg = data.clients.filter(c => c.status === 'approved');
  const all = reg.every(c => selected.has(c.id));
  reg.forEach(c => all ? selected.delete(c.id) : selected.add(c.id));
  renderClients();
};
$('rekeySel').onclick = async () => {
  const ids = [...selected], stop = $('revokeOld').checked;
  const manual = data.clients.filter(c => ids.includes(c.id) && c.manual).length;
  let msg = `Issue new keys to ${ids.length} client(s)?\n\n` + (stop
    ? 'Their current keys stop working NOW. App clients will have to register again.'
    : 'Their current keys keep working until each client starts using its new key.');
  if (manual) msg += `\n\n${manual} of them were added by hand: copy their new key into their config (Show key).`;
  if (!confirm(msg)) return;
  try {
    const r = await api('/api/admin/keys/rekey', {ids, revoke_old: stop});
    selected.clear(); $('revokeOld').checked = false; await load();
    alert(`New keys issued to ${r.count} client(s).`);
  } catch (err) { alert(err.message); }
};
$('newMaster').onclick = async () => {
  const move = $('moveAll').checked;
  if (!confirm('Generate a new master key?\n\n' + (move
    ? 'Every client also gets a new key from it. Old keys keep working until each client switches.'
    : 'No client is affected. Only new keys come from the new master.'))) return;
  try {
    const r = await api('/api/admin/keys/master', {move_all: move});
    $('moveAll').checked = false; await load();
    alert(`Master key v${r.version} is now active` + (move ? ` — ${r.moved} client(s) are getting new keys.` : '.'));
  } catch (err) { alert(err.message); }
};

function showKey(info, title) {
  const port = data.ntp_port !== 123 ? ' port ' + data.ntp_port : '';
  $('kmTitle').textContent = title || ('Key for ' + info.client.name);
  $('kmBody').innerHTML = `
    <p>Key ID <b class="mono">${info.key_id}</b>, ${esc(algName(info.key_type))}. Anyone with this key can get time from this server — treat it like a password.</p>
    <label>chrony — /etc/chrony/chrony.keys (replace this device's old line)</label><pre>${esc(info.chrony_key)}</pre>
    <label>chrony — /etc/chrony/chrony.conf</label><pre>keyfile /etc/chrony/chrony.keys\nserver ${esc(host)} iburst key ${info.key_id}${port}</pre>
    <label>Other NTP software</label><pre>key ID ${info.key_id}\nalgorithm ${esc(algName(info.key_type))}\nkey (hex) ${info.key_hex}</pre>
    <p class="muted small">The device's previous key keeps working until it uses this one.</p>`;
  $('keyModal').classList.remove('hide');
}
$('kmClose').onclick = () => $('keyModal').classList.add('hide');

document.addEventListener('click', async e => {
  const b = e.target.closest('button[data-a],button[data-k],button[data-m],button[data-u]'); if (!b) return;
  try {
    if (b.dataset.a) {
      const id = b.dataset.id, a = b.dataset.a, c = data.clients.find(x => x.id === id) || {};
      if (a === 'key') return showKey(await api(`/api/admin/clients/${id}/key`, {}));
      if (a === 'delete' && !confirm(`Delete ${c.name}? It stops getting time and is removed (its MACs are NOT blocked).`)) return;
      if (a === 'block' && !confirm(`Block ${c.name}?\n\nIts keys stop working immediately, it's told "registration blocked", and its MAC address(es) can't register again until you unblock them.`)) return;
      if (a === 'unblock' && !confirm(`Unblock ${c.name}? It's removed from the list and its MACs are unblocked — it can then register again.`)) return;
      if (a === 'stop-old-key' && !confirm(`Stop ${c.name}'s old key now? If it hasn't picked up its new key yet, it stops getting time` + (c.manual ? ' until you put the new key in its config.' : ' and must register again.'))) return;
      await api(`/api/admin/clients/${id}/${a}`, {});
    } else if (b.dataset.k) {
      const v = b.dataset.v;
      if (b.dataset.k === 'move') {
        if (!confirm('Give every client on this master a new key from the active master? Old keys keep working until each client switches.')) return;
        const r = await api(`/api/admin/keys/master/${v}/move`, {});
        alert(`${r.count} client(s) are getting new keys.`);
      } else {
        const n = +b.dataset.n;
        if (!confirm(`Retire master key v${v}? Its secret is erased for good.` + (n ? `\n\n${n} client(s) still use it and will STOP getting time; app clients must register again. Move them first if you can.` : ''))) return;
        await api(`/api/admin/keys/master/${v}/retire`, {});
      }
    } else if (b.dataset.m) {
      if (!confirm(`Unblock MAC ${b.dataset.m}? A device with it can register again.`)) return;
      await api(`/api/admin/macs/${encodeURIComponent(b.dataset.m)}/unblock`, {});
    } else if (b.dataset.u) {
      const n = b.dataset.n;
      if (b.dataset.u === 'delete') {
        if (!confirm(`Delete user ${n}? They're logged out and can't register clients any more.`)) return;
        await api(`/api/admin/users/${encodeURIComponent(n)}/delete`, {});
      } else {
        const pw = prompt(`New password for ${n} (8+ characters):`);
        if (!pw) return;
        await api(`/api/admin/users/${encodeURIComponent(n)}/password`, {password: pw});
        alert(`Password for ${n} changed — they've been logged out.`);
      }
    }
    await load();
  } catch (err) { alert(err.message); }
});

$('addBtn').onclick = () => { $('addForm').reset(); $('addModal').classList.remove('hide'); $('m_name').focus(); };
$('addCancel').onclick = () => $('addModal').classList.add('hide');
$('addForm').onsubmit = async e => {
  e.preventDefault();
  try {
    const info = await api('/api/admin/clients', {name: $('m_name').value, notes: $('m_notes').value, key_type: $('m_type').value});
    $('addModal').classList.add('hide'); await load(); showKey(info, 'Device added: ' + info.client.name);
  } catch (err) { alert(err.message); }
};
$('clearRej').onclick = async () => { await api('/api/admin/rejected/clear', {}); load(); };
$('logout').onclick = async () => { await api('/api/logout', {}); location.href = '/login'; };

// ---------------- settings ----------------
function fillSettings() {
  const s = data.settings;
  $('s_name').value = s.server_name;
  document.querySelectorAll('input[name=src]').forEach(r => r.checked = r.value === s.source);
  $('s_servers').value = (s.internet_servers || []).join('\n');
  $('s_gpsd').value = s.gpsd_addr; $('s_gpsoff').value = s.gps_offset_ms; $('s_fallback').checked = s.gps_fallback;
  $('s_clock24').checked = !!s.client_clock_24h; $('s_lstrat').value = s.local_stratum; $('s_poll').value = s.poll_seconds; $('s_deny').value = s.deny_mode;
  $('s_reg').checked = s.allow_registration; $('s_auto').checked = s.auto_approve_admin;
  gpsFillSelects();
  srcChanged();
}
function srcChanged() {
  const v = (document.querySelector('input[name=src]:checked') || {}).value;
  if (v === 'gps' && !$('s_gpsDev').value) {
    const first = [...$('s_gpsDev').options].find(o => o.value && o.value !== 'auto');
    $('s_gpsDev').value = first ? first.value : 'auto';
  }
  if (v !== 'gps' && $('s_gpsDev').value) $('s_gpsDev').value = '';
  $('localBox').classList.toggle('hide', v !== 'local');
}
document.querySelectorAll('input[name=src]').forEach(r => r.onchange = srcChanged);
function settingsBody() {
  return {
    server_name: $('s_name').value, source: (document.querySelector('input[name=src]:checked') || {}).value || 'internet',
    internet_servers: $('s_servers').value.split('\n'), gpsd_addr: $('s_gpsd').value,
    gps_offset_ms: parseFloat($('s_gpsoff').value) || 0, gps_fallback: $('s_fallback').checked,
    local_stratum: parseInt($('s_lstrat').value) || 10, poll_seconds: parseInt($('s_poll').value) || 64,
    deny_mode: $('s_deny').value, client_clock_24h: $('s_clock24').checked, allow_registration: $('s_reg').checked, auto_approve_admin: $('s_auto').checked};
}
async function saveSettings(msgEl) {
  try {
    const body = settingsBody();
    if (msgEl === 'srcMsg') {
      const src = await gpsApplyChoice($('s_gpsDev').value, $('s_gpsPPS').value);
      if (src) body.source = src; else if (body.source === 'gps') body.source = 'internet';
    }
    await api('/api/admin/settings', body);
    $(msgEl).textContent = 'Saved ✓'; setTimeout(() => $(msgEl).textContent = '', 3000);
    setTimeout(load, 1500);
    if (msgEl === 'srcMsg') setTimeout(() => { reloadGPS(); }, 2500);
  } catch (err) { $(msgEl).textContent = err.message; }
}
$('srcForm').onsubmit = e => { e.preventDefault(); saveSettings('srcMsg'); };
$('regForm').onsubmit = e => { e.preventDefault(); saveSettings('regMsg'); };

$('addUserForm').onsubmit = async e => {
  e.preventDefault();
  try {
    await api('/api/admin/users', {username: $('nu_name').value, password: $('nu_pw').value, role: $('nu_role').value});
    $('nuMsg').style.color = 'var(--ok)'; $('nuMsg').textContent = 'Added ✓'; $('addUserForm').reset(); load();
  } catch (err) { $('nuMsg').style.color = 'var(--bad)'; $('nuMsg').textContent = err.message; }
};
$('pwForm').onsubmit = async e => {
  e.preventDefault();
  if ($('a_new').value !== $('a_new2').value) { $('pwMsg').style.color = 'var(--bad)'; return $('pwMsg').textContent = 'New passwords do not match'; }
  try {
    await api('/api/admin/password', {current: $('a_cur').value, new: $('a_new').value});
    $('pwMsg').style.color = 'var(--ok)'; $('pwMsg').textContent = 'Changed ✓ (other browsers were logged out)'; $('pwForm').reset();
  } catch (err) { $('pwMsg').style.color = 'var(--bad)'; $('pwMsg').textContent = err.message; }
};

// ---------------- updates ----------------
let updBusy = false;
$('updPick').onclick = () => $('updFile').click();
$('updFile').onchange = () => {
  const f = $('updFile').files[0];
  $('updName').textContent = f ? `${f.name} (${(f.size / 1048576).toFixed(1)} MB)` : 'no file chosen';
  $('updGo').disabled = !f;
};
function showUpdStatus(up) {
  const s = (up && up.status) || {};
  const txt = {
    idle: '', queued: `⏳ ${esc(s.version)}: signature verified — waiting for the installer…`,
    applying: `⏳ Installing ${esc(s.version)}…`,
    applied: `✅ ${esc(s.version)} ${esc(s.message)} (${ago(s.at)})`,
    failed: `❌ Update ${esc(s.version || '')} failed: ${esc(s.message)} (${ago(s.at)})`}[s.state] || '';
  $('updStatus').innerHTML = txt + (up && up.updater_missing ? '<br><span style="color:var(--warn)">Nothing picked it up — is the server installed with the current installer (advntp-updater.path)?</span>' : '');
}
$('updGo').onclick = async () => {
  const f = $('updFile').files[0]; if (!f) return;
  if (!confirm(`Install ${f.name}?\n\nThe server checks the signature, installs it and restarts (and reboots if the update requires). Time service pauses for a few seconds.`)) return;
  updBusy = true; $('updGo').disabled = true; $('updPick').disabled = true;
  $('updProg').classList.remove('hide'); $('updBar').style.width = '0%';
  $('updStatus').textContent = 'Uploading…';
  const fd = new FormData(); fd.append('file', f);
  const xhr = new XMLHttpRequest();
  xhr.open('POST', '/api/admin/update');
  xhr.setRequestHeader('X-Requested-With', 'advntp');
  xhr.upload.onprogress = ev => { if (ev.lengthComputable) $('updBar').style.width = (100 * ev.loaded / ev.total).toFixed(0) + '%'; };
  xhr.onload = () => {
    let j = {}; try { j = JSON.parse(xhr.responseText); } catch (_) {}
    if (xhr.status !== 200) { updBusy = false; $('updGo').disabled = false; $('updPick').disabled = false; $('updProg').classList.add('hide');
      $('updStatus').innerHTML = '❌ ' + esc(j.error || xhr.statusText); return; }
    $('updStatus').innerHTML = `⏳ ${esc(j.version)} verified — installing${j.reboot ? ' and rebooting' : ''}. The server restarts, so you'll be asked to log in again in a moment.`;
    waitForVersion(j.version);
  };
  xhr.onerror = () => { updBusy = false; $('updStatus').textContent = '❌ upload failed'; $('updGo').disabled = false; $('updPick').disabled = false; };
  xhr.send(fd);
};
async function waitForVersion(v) {
  const end = Date.now() + 10 * 60 * 1000;
  while (Date.now() < end) {
    await new Promise(r => setTimeout(r, 3000));
    try {
      const up = await api('/api/admin/update');
      showUpdStatus(up);
      if (up.status && up.status.state === 'failed') break;
      if (up.current && up.current.startsWith(v) || (up.status && up.status.state === 'applied' && up.status.version === v && !up.status.reboot)) {
        $('updStatus').innerHTML = `✅ Now running ${esc(up.current)}. Reloading…`;
        setTimeout(() => location.reload(), 2000); return;
      }
    } catch (_) { $('updStatus').innerHTML = `⏳ Server restarting${'.'.repeat(1 + (Date.now() / 3000) % 3 | 0)}`; }
  }
  updBusy = false; $('updGo').disabled = false; $('updPick').disabled = false; $('updProg').classList.add('hide');
}

// ---------------- client updates ----------------
let cupdBusy = false;
$('cupdPick').onclick = () => $('cupdFile').click();
$('cupdFile').onchange = () => {
  const f = $('cupdFile').files[0];
  $('cupdName').textContent = f ? `${f.name} (${(f.size / 1048576).toFixed(1)} MB)` : 'no file chosen';
  $('cupdGo').disabled = !f;
};
$('cupdGo').onclick = () => {
  const f = $('cupdFile').files[0]; if (!f) return;
  cupdBusy = true; $('cupdGo').disabled = true; $('cupdPick').disabled = true;
  $('cupdProg').classList.remove('hide'); $('cupdBar').style.width = '0%';
  $('cupdStatus').textContent = 'Uploading…';
  const fd = new FormData(); fd.append('file', f);
  const xhr = new XMLHttpRequest();
  xhr.open('POST', '/api/admin/client-update');
  xhr.setRequestHeader('X-Requested-With', 'advntp');
  xhr.upload.onprogress = ev => { if (ev.lengthComputable) $('cupdBar').style.width = (100 * ev.loaded / ev.total).toFixed(0) + '%'; };
  const done = () => { cupdBusy = false; $('cupdPick').disabled = false; $('cupdProg').classList.add('hide'); };
  xhr.onload = async () => {
    let j = {}; try { j = JSON.parse(xhr.responseText); } catch (_) {}
    done();
    if (xhr.status !== 200) { $('cupdGo').disabled = false; $('cupdStatus').innerHTML = '❌ ' + esc(j.error || xhr.statusText); return; }
    $('cupdFile').value = ''; $('cupdName').textContent = 'no file chosen';
    await load(); showClientUpd();
  };
  xhr.onerror = () => { done(); $('cupdGo').disabled = false; $('cupdStatus').textContent = '❌ upload failed'; };
  xhr.send(fd);
};
const selNames = ids => data.clients.filter(c => ids.includes(c.id)).map(c => c.name);
const skippedText = sk => Object.entries(sk || {}).map(([n, why]) => `• ${n}: ${why}`).join('\n');
$('updSel').onclick = () => {
  const i = data.client_update;
  if (!i) { alert('Upload a client update file first: Settings → Client updates.'); showTab('settings'); location.hash = '#s-cupd'; return; }
  const ids = [...selected];
  $('pushWhat').innerHTML = `Install <b class="mono">${esc(i.version)}</b> on: ${selNames(ids).map(esc).join(', ')}`;
  $('p_user').value = ''; $('p_pw').value = ''; $('pushMsg').textContent = '';
  $('pushModal').classList.remove('hide'); $('p_user').focus();
};
$('pushCancel').onclick = () => { $('p_pw').value = ''; $('pushModal').classList.add('hide'); };
$('pushForm').onsubmit = async e => {
  e.preventDefault();
  $('pushGo').disabled = true;
  try {
    const r = await api('/api/admin/client-update/push', {ids: [...selected], username: $('p_user').value, password: $('p_pw').value});
    $('p_pw').value = ''; $('pushModal').classList.add('hide');
    selected.clear(); await load();
    const sk = skippedText(r.skipped);
    alert(`Update queued for ${r.queued} client(s). Each one picks it up at its next check-in (within a minute) and reports back here.` + (sk ? '\n\nNot queued:\n' + sk : ''));
  } catch (err) { $('pushMsg').innerHTML = '<span style="color:var(--bad)">' + esc(err.message) + '</span>'; }
  $('pushGo').disabled = false;
};
$('rebootSel').onclick = async () => {
  const ids = [...selected];
  if (!confirm(`Reboot these computers?\n\n${selNames(ids).join(', ')}\n\nEach one restarts within about a minute (at its next check-in). Anyone using them will lose unsaved work.`)) return;
  try {
    const r = await api('/api/admin/client-jobs/reboot', {ids});
    selected.clear(); await load();
    const sk = skippedText(r.skipped);
    alert(`Reboot queued for ${r.queued} client(s).` + (sk ? '\n\nNot queued:\n' + sk : ''));
  } catch (err) { alert(err.message); }
};

load().then(() => { fillSettings(); loadSparks(); loadAlerts(true); });
setInterval(() => { if (document.visibilityState === 'visible' && !updBusy) load().catch(() => {}); }, 5000);

// links and buttons that open a tab, a history graph or a dialog (no inline
// handlers: the page's security policy only runs script from our own files)
document.addEventListener('click', e => {
  const el = e.target.closest('[data-go]');
  if (!el) return;
  const f = {openHistory, showTab, relayNetsOpen}[el.dataset.go];
  if (!f) return;
  e.preventDefault();
  f(el.dataset.arg);
});

// ---------- backup and restore ----------
$('bkForm').onsubmit = async e => {
  e.preventDefault();
  const pw = $('bkPw').value;
  if (pw.length < 10) { $('bkMsg').innerHTML = pill('use at least 10 characters', 'bad'); return; }
  if (pw !== $('bkPw2').value) { $('bkMsg').innerHTML = pill('the passwords don\'t match', 'bad'); return; }
  $('bkGo').disabled = true; $('bkMsg').textContent = 'Making the backup…';
  try {
    const r = await fetch('/api/admin/backup', {method: 'POST', headers: {'Content-Type': 'application/json', 'X-Requested-With': 'advntp'}, body: JSON.stringify({password: pw})});
    if (!r.ok) { let j = {}; try { j = await r.json(); } catch (_) {} throw new Error(j.error || r.statusText); }
    const blob = await r.blob();
    const name = (/filename="([^"]+)"/.exec(r.headers.get('Content-Disposition') || '') || [])[1] || 'advntp.advntp-backup';
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob); a.download = name;
    document.body.appendChild(a); a.click(); a.remove();
    setTimeout(() => URL.revokeObjectURL(a.href), 10000);
    $('bkPw').value = $('bkPw2').value = '';
    $('bkMsg').innerHTML = pill('downloaded ' + name, 'ok');
  } catch (err) { $('bkMsg').innerHTML = pill(err.message, 'bad'); }
  finally { $('bkGo').disabled = false; }
};

let rsInfo = null;
$('rsPick').onclick = () => $('rsFile').click();
$('rsFile').onchange = () => {
  const f = $('rsFile').files[0];
  $('rsName').textContent = f ? f.name : 'no file chosen';
  $('rsCheck').disabled = !f; $('rsGo').disabled = true; rsInfo = null; $('rsStatus').textContent = '';
};
$('rsPw').oninput = () => { $('rsGo').disabled = true; rsInfo = null; };
async function restoreCall(check) {
  const fd = new FormData();
  fd.append('file', $('rsFile').files[0]); fd.append('password', $('rsPw').value);
  if (check) fd.append('check', '1');
  const r = await fetch('/api/admin/restore', {method: 'POST', headers: {'X-Requested-With': 'advntp'}, body: fd});
  let j = {}; try { j = await r.json(); } catch (_) {}
  if (!r.ok) throw new Error(j.error || r.statusText);
  return j;
}
$('rsCheck').onclick = async () => {
  $('rsStatus').textContent = 'Checking…'; $('rsGo').disabled = true;
  try {
    rsInfo = await restoreCall(true);
    $('rsStatus').innerHTML = pill('password OK', 'ok') + ` Backup of <b>${esc(rsInfo.server)}</b> made ${esc(new Date(rsInfo.created).toLocaleString(undefined, {hour12: !h24}))} by version ${esc(rsInfo.version)}: ` +
      `<b>${rsInfo.clients}</b> client${rsInfo.clients === 1 ? '' : 's'}, <b>${rsInfo.users}</b> login${rsInfo.users === 1 ? '' : 's'}` + (rsInfo.certificate ? ', HTTPS certificate' : '') + '.';
    $('rsGo').disabled = false;
  } catch (err) { $('rsStatus').innerHTML = pill(err.message, 'bad'); }
};
$('rsGo').onclick = async () => {
  if (!rsInfo) return;
  if (!confirm(`Restore the backup of ${rsInfo.server}?\n\nEverything on this server is replaced by the backup: settings, logins, keys and all ${rsInfo.clients} clients. The server restarts, and you log in with the backup's admin login.`)) return;
  $('rsGo').disabled = $('rsCheck').disabled = true; $('rsStatus').textContent = 'Restoring…';
  try {
    await restoreCall(false);
    $('rsStatus').innerHTML = '⏳ Restored — the server is restarting…' + (rsInfo.certificate ? ' It now uses the backup\'s HTTPS certificate, so your browser may warn about the certificate once.' : '');
    const end = Date.now() + 120000;
    await new Promise(r => setTimeout(r, 4000));
    while (Date.now() < end) {
      try { const r = await fetch('/api/time', {cache: 'no-store'}); if (r.ok) { location.href = '/login'; return; } } catch (_) {}
      await new Promise(r => setTimeout(r, 2000));
    }
    $('rsStatus').innerHTML = pill('the server hasn\'t come back yet — check it with: sudo systemctl status advntpd', 'warn');
  } catch (err) { $('rsStatus').innerHTML = pill(err.message, 'bad'); $('rsCheck').disabled = false; }
};

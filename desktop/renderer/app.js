const $ = id => document.getElementById(id);
const show = (id, on) => $(id).classList.toggle('hide', !on);

let info = null;
let st = null;            // last /status from the agent
let skew = 0;             // agent clock vs this renderer (same machine → ~0)
let pendingReg = null;    // registration waiting for fingerprint confirmation
let busy = false;
let prevStatus = null;    // to announce "registration successful" once
let okBannerUntil = 0;

async function agent(method, path, body) {
  const r = await window.ntp.agent(method, path, body);
  if (!r.ok) throw new Error(r.error || 'agent error');
  return r.data;
}

const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' })[c]);
const isSystem = () => st && st.mode === 'system';

// Changes to the system time client (which server it trusts) need a login of
// an administrator of this computer, checked by the system agent itself.
// fn(extra) does the request with the login added; the dialog stays open on a
// wrong password. Resolves true when done, false when cancelled.
let caAction = null;
function asComputerAdmin(why, fn) {
  if (!isSystem()) return fn({}).then(() => true);
  return new Promise(resolve => {
    caAction = { fn, resolve };
    $('caWhy').textContent = why;
    $('caErr').textContent = '';
    $('caPass').value = '';
    show('caModal', true);
    ($('caUser').value ? $('caPass') : $('caUser')).focus();
  });
}
$('caCancel').onclick = () => {
  $('caPass').value = ''; show('caModal', false);
  if (caAction) caAction.resolve(false);
  caAction = null;
};
$('caForm').onsubmit = async e => {
  e.preventDefault();
  if (!caAction) return;
  $('caOk').disabled = true; $('caErr').textContent = '';
  try {
    await caAction.fn({ admin_user: $('caUser').value.trim(), admin_password: $('caPass').value });
    $('caPass').value = ''; show('caModal', false);
    caAction.resolve(true); caAction = null;
  } catch (err) {
    $('caErr').textContent = err.message;
    $('caPass').select();
  } finally { $('caOk').disabled = false; }
};

function banner(text, cls) {
  if (Date.now() < okBannerUntil && cls !== 'ok') return;
  $('banner').textContent = text || '';
  $('banner').className = 'banner ' + (cls || '') + (text ? '' : ' hide');
}

// ---------- rendering ----------

const isAndroid = () => info && info.platform === 'android';

function render() {
  if (!st) return;
  const android = isAndroid();
  const reg = st.registered, rs = st.reg_status;
  const approved = reg && rs === 'approved';
  show('setupView', !reg);
  show('waitView', reg && !approved);
  show('clockView', approved);
  show('footer', true);
  show('forget', reg);
  show('footAdmin', reg || android);
  show('adminOnly', android && !reg);
  show('adminOnlyHint', android && !reg);

  if (!reg && !$('fName').value) $('fName').value = info.hostname;

  if (reg && !approved) {
    const blocked = rs === 'blocked';
    show('spinner', !blocked);
    show('openAdmin', !blocked);
    $('waitTitle').textContent = blocked ? 'Registration blocked' : 'Registration pending';
    $('waitTitle').style.color = blocked ? 'var(--bad)' : '';
    $('waitText').textContent = blocked
      ? 'The server admin blocked or removed this device, and its key has been deleted. Start over to register again.'
      : `Approve “${st.name}” on the Clients page of ${st.server}/admin. This screen updates by itself.`;
    $('cancelReg').textContent = blocked ? 'Start over' : 'Cancel registration';
  }
  if (prevStatus === 'pending' && rs === 'approved') {
    okBannerUntil = Date.now() + 6000;
    banner('Registration successful — this device received its key.', 'ok');
  }
  prevStatus = rs;

  if (approved) {
    const l = st.last;
    $('sOff').textContent = l ? fmtMs(l.offset_ms) : '-';
    $('sDelay').textContent = l ? l.delay_ms.toFixed(1) + ' ms' : '-';
    $('sLast').textContent = l ? ago(l.at_ms) : '-';
    const synced = l && l.leap !== 3 && !st.last_error;
    $('syncPill').textContent = st.last_error ? 'problem' : !l ? 'first check…' : l.leap === 3 ? 'server unsynchronized' : 'authenticated ✓';
    $('syncPill').className = 'pill ' + (synced ? 'ok' : l ? 'warn' : '');
    $('refPill').textContent = l ? `stratum ${l.stratum} · ${l.refid}` : '';
    show('refPill', !!l);

    $('setClock').closest('label').classList.toggle('hide', android);
    $('setClock').checked = !!st.set_clock;
    $('setClock').disabled = !st.can_set_clock;
    $('setClockHint').textContent = android
      ? 'Android doesn’t let apps change the clock, so this phone shows authenticated server time while the app is open.'
      : st.can_set_clock
      ? (st.set_clock ? 'Keeps the clock within about a millisecond of the server: small differences are corrected gradually, big ones in one step.' : 'Only showing server time right now.')
      : info.platform === 'darwin'
        ? 'Install the system time client below to let advntp keep this Mac’s clock, or use “Set Mac clock now” for a one-off correction (asks for your password).'
        : 'Install the system time client below to let advntp set this computer’s clock.';
    if (document.activeElement !== $('interval')) $('interval').value = String(st.interval_sec);
    show('macSet', info.platform === 'darwin' && st.mode !== 'system');
    $('adjustInfo').textContent = st.last_adjust ? 'Last correction: ' + st.last_adjust : '';
    if (st.key) {
      $('keyInfo').innerHTML = `ID <span class="mono">${esc(st.key.id)}</span> · ${esc(st.key.alg)} · issued ${new Date(st.key.issued).toLocaleString(undefined, st.clock24 ? { hour12: false } : {})}` +
        (st.last_checkin_ms ? `<br><span class="muted">last check-in ${ago(st.last_checkin_ms)} — new keys from the server arrive automatically</span>` : '');
    }
    $('keyEvent').textContent = st.last_event || '';
    $('srvAddr').textContent = st.server + '  (time: ' + st.ntp + ')';
    $('histInfo').textContent = (st.history || []).length ? `${st.history.length} checks` : '';
    drawChart(st.history || []);
  }

  if (st.last_error && reg) banner(st.last_error, rs === 'approved' ? 'warn' : '');
  else if (Date.now() >= okBannerUntil) banner('');

  // system integration card
  const sys = st.mode === 'system';
  if (info.canInstallService) {
    $('svcText').innerHTML = sys
      ? `<span class="pill ok">active</span> Advanced Time Client is this computer’s time client${info.platform === 'win32' ? ' (Windows Time is disabled)' : info.platform === 'darwin' ? ' (Apple’s “Set time and date automatically” is off)' : ' (timesyncd/chrony disabled)'}. It keeps running when this window is closed.`
      : `<span class="pill">standalone</span> The app only runs while open and doesn’t change the clock. Install the system time client to replace ${info.platform === 'win32' ? 'Windows Time' : info.platform === 'darwin' ? 'Apple’s network time' : 'systemd-timesyncd / chrony'}.`;
    $('svcBtn').textContent = sys ? 'Remove system time client' : 'Install as system time client';
    $('svcBtn').className = sys ? '' : 'primary';
    // only after the registration is successful
    $('svcBtn').disabled = !sys && !approved;
    if (!sys && !approved) $('svcText').innerHTML += '<br><span class="muted">Available once the registration is successful.</span>';
  } else if (android) {
    $('svcCard').querySelector('h3').textContent = 'This phone';
    $('svcText').innerHTML = `<span class="pill">standalone</span> The app shows authenticated server time and checks in with the server while it’s open (it appears on the server’s Dashboard). Android keeps its own clock.`;
    show('svcBtn', false);
  } else {
    $('svcText').innerHTML = `<span class="pill">standalone</span> On macOS the app runs on its own and shows authenticated server time. macOS keeps its own time sync.`;
    show('svcBtn', false);
  }
  const parts = [];
  if (reg) parts.push(`${st.name} → ${st.server}`);
  parts.push(`app ${info.version} · agent ${st.version}`);
  $('footInfo').textContent = parts.join(' · ');
}

const fmtMs = v => (v >= 0 ? '+' : '') + (Math.abs(v) >= 1000 ? (v / 1000).toFixed(2) + ' s' : Math.abs(v) >= 10 ? v.toFixed(1) + ' ms' : v.toFixed(2) + ' ms');
function ago(t) {
  const s = Math.max(0, (Date.now() - t) / 1000);
  return s < 60 ? Math.round(s) + 's ago' : s < 3600 ? Math.round(s / 60) + 'm ago' : Math.round(s / 3600) + 'h ago';
}

function drawChart(h) {
  const c = $('chart'), dpr = window.devicePixelRatio || 1;
  const W = c.clientWidth, H = 110;
  c.width = W * dpr; c.height = H * dpr;
  const g = c.getContext('2d');
  g.scale(dpr, dpr);
  g.clearRect(0, 0, W, H);
  g.font = '11px system-ui'; g.fillStyle = '#8b98a8';
  if (h.length < 2) { g.fillText('Collecting data…', 8, H / 2); return; }
  const vals = h.map(p => p.off);
  let m = Math.max(1, ...vals.map(Math.abs)) * 1.15;
  const y = v => H / 2 - (v / m) * (H / 2 - 12);
  g.strokeStyle = '#2a3340'; g.lineWidth = 1;
  g.beginPath(); g.moveTo(0, y(0)); g.lineTo(W, y(0)); g.stroke();
  g.fillText('+' + m.toFixed(m < 10 ? 1 : 0) + ' ms', 4, 11);
  g.fillText('−' + m.toFixed(m < 10 ? 1 : 0) + ' ms', 4, H - 3);
  g.strokeStyle = '#4cc2ff'; g.lineWidth = 2; g.lineJoin = 'round';
  g.beginPath();
  h.forEach((p, i) => { const x = 40 + (i / (h.length - 1)) * (W - 48); i ? g.lineTo(x, y(p.off)) : g.moveTo(x, y(p.off)); });
  g.stroke();
}

// smooth clock: local time + measured offset
const pad = (n, w = 2) => String(n).padStart(w, '0');
function tick() {
  if (st && st.last) {
    const now = new Date(Date.now() + skew + st.last.offset_ms);
    $('time').innerHTML = `${pad(now.getHours())}:${pad(now.getMinutes())}:${pad(now.getSeconds())}<small>.${pad(Math.floor(now.getMilliseconds() / 100), 1)}</small>`;
    $('date').textContent = now.toLocaleDateString(undefined, { weekday: 'long', year: 'numeric', month: 'long', day: 'numeric' });
  }
  requestAnimationFrame(tick);
}

async function poll() {
  try {
    const t0 = Date.now();
    st = await agent('GET', '/status');
    skew = st.now_ms - (t0 + Date.now()) / 2;
    if (Math.abs(skew) < 50) skew = 0; // same machine; ignore IPC jitter
    info = await window.ntp.info();
    render();
  } catch (e) {
    banner('Cannot talk to the advntp agent: ' + e.message);
  }
}

// ---------- actions ----------

$('regForm').onsubmit = async e => {
  e.preventDefault();
  $('regErr').textContent = '';
  $('regBtn').disabled = true;
  try {
    const fp = await agent('GET', '/fingerprint?server=' + encodeURIComponent($('fServer').value));
    pendingReg = { server: fp.server, name: $('fName').value, fingerprint: fp.fingerprint };
    $('fpText').textContent = fp.fingerprint.match(/.{1,4}/g).join(' ');
    show('fpModal', true);
  } catch (err) {
    $('regErr').textContent = err.message;
  } finally { $('regBtn').disabled = false; }
};
$('fpNo').onclick = () => { pendingReg = null; show('fpModal', false); };
$('fpYes').onclick = () => {
  show('fpModal', false);
  if (pendingReg && pendingReg.adminOnly) { // Android: open the admin pages, pinned to this certificate
    window.ntp.openAdmin(pendingReg.server, pendingReg.fingerprint);
    pendingReg = null;
    return;
  }
  $('lmServer').textContent = pendingReg.server;
  $('lmErr').textContent = '';
  $('lmPass').value = '';
  $('lmCaPass').value = '';
  show('lmSys', isSystem());
  if (!$('lmUser').value) $('lmUser').value = 'admin';
  show('loginModal', true);
  $('lmPass').focus();
};
$('lmCancel').onclick = () => { $('lmPass').value = ''; $('lmCaPass').value = ''; pendingReg = null; show('loginModal', false); };
$('loginForm').onsubmit = async e => {
  e.preventDefault();
  $('lmOk').disabled = true; $('lmErr').textContent = '';
  try {
    const ca = isSystem() ? { admin_user: $('lmCaUser').value.trim(), admin_password: $('lmCaPass').value } : {};
    await agent('POST', '/register', { ...pendingReg, username: $('lmUser').value, password: $('lmPass').value, ...ca });
    $('lmPass').value = ''; $('lmCaPass').value = '';
    show('loginModal', false);
    pendingReg = null;
    await poll();
  } catch (err) {
    $('lmErr').textContent = err.message;   // e.g. wrong admin username or password: try again
    $('lmPass').select();
  } finally { $('lmOk').disabled = false; }
};

const adminUrl = () => st && st.server ? st.server + '/admin' : null;
$('openAdmin').onclick = $('footAdmin').onclick = () => {
  if (window.ntp.openAdmin) { // Android: admin pages inside the app
    if (st && st.registered && st.fingerprint) return window.ntp.openAdmin(st.server, st.fingerprint);
    return $('adminOnly').click();
  }
  if (adminUrl()) window.ntp.openExternal(adminUrl());
};
$('adminOnly').onclick = async () => {
  $('regErr').textContent = '';
  if (!$('fServer').value.trim()) { $('regErr').textContent = 'Type the server address first.'; $('fServer').focus(); return; }
  try {
    const fp = await agent('GET', '/fingerprint?server=' + encodeURIComponent($('fServer').value));
    pendingReg = { adminOnly: true, server: fp.server, fingerprint: fp.fingerprint };
    $('fpText').textContent = fp.fingerprint.match(/.{1,4}/g).join(' ');
    show('fpModal', true);
  } catch (err) { $('regErr').textContent = err.message; }
};

async function forget(confirmText) {
  if (confirmText && !confirm(confirmText)) return;
  try {
    if (await asComputerAdmin('Forgetting the registration stops this computer getting time from the server.',
      extra => agent('POST', '/forget', extra))) await poll();
  } catch (err) { banner(err.message); }
}
$('cancelReg').onclick = () => forget();
$('forget').onclick = () => forget('Forget this registration? The device will need to register and be approved again.');

$('setClock').onchange = async () => {
  try { await agent('POST', '/settings', { set_clock: $('setClock').checked }); } catch (err) { banner(err.message); }
  poll();
};
$('interval').onchange = async () => {
  try { await agent('POST', '/settings', { interval_sec: parseInt($('interval').value, 10) }); } catch (err) { banner(err.message); }
  poll();
};
$('syncNow').onclick = async () => { await agent('POST', '/sync').catch(() => {}); setTimeout(poll, 2000); };

$('macSet').onclick = async () => {
  $('macSet').disabled = true;
  const r = await window.ntp.setClockOnce();
  $('macSet').disabled = false;
  $('adjustInfo').textContent = r.ok ? r.message : r.error;
  setTimeout(() => agent('POST', '/sync').catch(() => {}), 500);
};

$('svcBtn').onclick = async () => {
  if (busy) return;
  const removing = st.mode === 'system';
  if (removing && !confirm('Give time-keeping back to the operating system?')) return;
  busy = true; $('svcBtn').disabled = true; $('svcErr').textContent = '';
  $('svcBtn').textContent = removing ? 'Removing…' : 'Installing… (approve the admin prompt)';
  const r = removing ? await window.ntp.uninstallService() : await window.ntp.installService();
  busy = false; $('svcBtn').disabled = false;
  if (!r.ok) $('svcErr').textContent = r.error;
  await poll();
};

$('chgServer').onclick = () => { $('srvNew').value = ''; $('srvErr').textContent = ''; show('srvForm', true); $('srvNew').focus(); };
$('srvCancel').onclick = () => show('srvForm', false);
$('srvForm').onsubmit = async e => {
  e.preventDefault();
  try {
    if (await asComputerAdmin('Changing the server address.',
      extra => agent('POST', '/server', { server: $('srvNew').value, ...extra }))) { show('srvForm', false); await poll(); }
  } catch (err) { $('srvErr').textContent = err.message; }
};

window.addEventListener('resize', () => st && st.history && drawChart(st.history));

(async () => {
  info = await window.ntp.info();
  await poll();
  setInterval(poll, 1500);
  tick();
})();

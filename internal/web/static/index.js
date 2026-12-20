let offset = 0, haveSync = false, utc = false;
const $ = id => document.getElementById(id);

async function sample() {
  const t0 = performance.now();
  const r = await fetch('/api/time', {cache: 'no-store'});
  const j = await r.json();
  const t1 = performance.now();
  const rtt = t1 - t0;
  // server time at the moment we received the reply ≈ server + rtt/2
  const localAtRecv = performance.timeOrigin + t1;
  return {rtt, off: j.unix_ms + rtt / 2 - localAtRecv, j};
}

async function sync() {
  try {
    let best = null;
    for (let i = 0; i < 5; i++) {
      const s = await sample();
      if (!best || s.rtt < best.rtt) best = s;
    }
    offset = best.off; haveSync = true;
    const j = best.j;
    $('name').textContent = j.server_name || 'Advanced Time Server';
    document.title = j.server_name || 'Advanced Time Server';
    $('sync').textContent = j.synced ? 'synchronized' : 'server not synchronized';
    $('sync').className = 'pill ' + (j.synced ? 'ok' : 'warn');
    $('src').textContent = (j.source || '?') + ' · stratum ' + j.stratum + (j.refid ? ' · ' + j.refid : '');
    const d = Math.round(-offset);
    $('dev').textContent = Math.abs(d) < 50 ? 'this device is in sync (±' + Math.round(best.rtt / 2) + ' ms)'
      : 'this device is ' + Math.abs(d) + ' ms ' + (d > 0 ? 'ahead' : 'behind');
    $('dev').className = 'pill ' + (Math.abs(d) < 500 ? '' : 'warn');
  } catch (e) {
    $('sync').textContent = 'cannot reach server'; $('sync').className = 'pill bad';
  }
}

const pad = (n, w = 2) => String(n).padStart(w, '0');
function draw() {
  if (haveSync) {
    const now = new Date(performance.timeOrigin + performance.now() + offset);
    const h = utc ? now.getUTCHours() : now.getHours();
    const m = utc ? now.getUTCMinutes() : now.getMinutes();
    const s = utc ? now.getUTCSeconds() : now.getSeconds();
    $('time').innerHTML = pad(h) + ':' + pad(m) + ':' + pad(s) + '<small>.' + pad(now.getMilliseconds(), 3) + '</small>';
    $('date').textContent = now.toLocaleDateString(undefined, {weekday: 'long', year: 'numeric', month: 'long', day: 'numeric', timeZone: utc ? 'UTC' : undefined})
      + ' · ' + (utc ? 'UTC' : Intl.DateTimeFormat().resolvedOptions().timeZone);
  }
  requestAnimationFrame(draw);
}
$('tzLocal').onclick = () => { utc = false; $('tzLocal').className = 'on'; $('tzUTC').className = ''; };
$('tzUTC').onclick = () => { utc = true; $('tzUTC').className = 'on'; $('tzLocal').className = ''; };
sync(); setInterval(sync, 60000); draw();

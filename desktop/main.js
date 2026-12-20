// Advanced Time Client desktop app: a GUI on top of the advntp-client agent.
// - If the system agent (Windows startup task / Linux service / Mac LaunchDaemon) is running, the
//   app talks to it: it owns this computer's clock.
// - Otherwise the app starts its own agent ("standalone"): shows server time,
//   doesn't change the clock (macOS can still set it once with a password).
const { app, BrowserWindow, ipcMain, shell, nativeImage } = require('electron');
const path = require('path');
const fs = require('fs');
const os = require('os');
const crypto = require('crypto');
const { spawn, execFile } = require('child_process');

const SYSTEM_ADDR = '127.0.0.1:47123';
const isWin = process.platform === 'win32';
const isMac = process.platform === 'darwin';
const isLinux = process.platform === 'linux';

let win = null;
let agent = { base: null, token: null, mode: null, child: null };

function agentBinary() {
  const exe = isWin ? 'advntp-client.exe' : 'advntp-client';
  if (app.isPackaged) return path.join(process.resourcesPath, 'bin', exe);
  const osName = isWin ? 'win' : isMac ? 'mac' : 'linux';
  return path.join(__dirname, 'bin', `${osName}-${process.arch}`, exe);
}

const userCfg = () => path.join(app.getPath('userData'), 'client.json');

// Earlier versions were called "ntpauth" / "Advanced NTP Service" / "Advanced Time Server": reuse
// their standalone registration once.
function migrateOldAppConfig() {
  try {
    // old app folder, or where the command-line client may have moved it
    const old = ['Advanced Time Server', 'Advanced NTP Service', 'ntpauth', 'advntp'].map(d => path.join(app.getPath('appData'), d, 'client.json')).find(f => fs.existsSync(f));
    if (!fs.existsSync(userCfg()) && old) {
      fs.mkdirSync(path.dirname(userCfg()), { recursive: true });
      fs.copyFileSync(old, userCfg());
    }
  } catch (_) { /* best effort */ }
}

function systemTokenPath() {
  if (isWin) return path.join(process.env.ProgramData || 'C:\\ProgramData', 'advntp', 'agent.token');
  if (isLinux) return '/etc/advntp/agent.token';
  if (isMac) return '/Library/Application Support/advntp/agent.token';
  return null;
}

async function call(base, token, method, p, body) {
  const ctl = new AbortController();
  const t = setTimeout(() => ctl.abort(), 20000);
  try {
    const r = await fetch(`http://${base}${p}`, {
      method, signal: ctl.signal,
      headers: { 'X-Agent-Token': token, 'Content-Type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const data = await r.json().catch(() => ({}));
    return { ok: r.ok, status: r.status, data };
  } finally { clearTimeout(t); }
}

async function trySystemAgent() {
  const tp = systemTokenPath();
  if (!tp) return false;
  try {
    const token = fs.readFileSync(tp, 'utf8').trim();
    const r = await call(SYSTEM_ADDR, token, 'GET', '/status');
    if (r.ok && r.data.mode === 'system') {
      stopChild();
      agent = { base: SYSTEM_ADDR, token, mode: 'system', child: null };
      return true;
    }
  } catch (_) { /* not installed / not running */ }
  return false;
}

function stopChild() {
  if (agent.child) {
    try { agent.child.stdin.end(); agent.child.kill(); } catch (_) {}
    agent.child = null;
  }
}

function startAppAgent() {
  return new Promise((resolve, reject) => {
    const token = crypto.randomBytes(24).toString('hex');
    const bin = agentBinary();
    if (!fs.existsSync(bin)) return reject(new Error('agent binary missing: ' + bin));
    const child = spawn(bin, ['agent', '-config', userCfg()], {
      env: { ...process.env, ADVNTP_AGENT_TOKEN: token },
      windowsHide: true, stdio: ['pipe', 'pipe', 'pipe'],
    });
    let buf = '';
    const timer = setTimeout(() => reject(new Error('agent did not start')), 8000);
    child.stdout.on('data', d => {
      buf += d.toString();
      const m = buf.match(/ADVNTP_AGENT_LISTEN (\S+)/);
      if (m && !agent.child) {
        clearTimeout(timer);
        agent = { base: m[1], token, mode: 'app', child };
        resolve();
      }
    });
    child.stderr.on('data', d => console.log('[agent]', d.toString().trim()));
    child.on('exit', code => { if (agent.child === child) agent.child = null; console.log('agent exited', code); });
    child.on('error', e => { clearTimeout(timer); reject(e); });
  });
}

async function connect() {
  if (await trySystemAgent()) return;
  if (!agent.child) await startAppAgent();
}

// ---------- elevation helpers ----------

function run(cmd, args) {
  return new Promise(resolve => {
    execFile(cmd, args, { windowsHide: true, maxBuffer: 1 << 20 }, (err, stdout, stderr) =>
      resolve({ code: err ? (err.code ?? 1) : 0, out: (stdout + '\n' + stderr).trim() }));
  });
}

const psq = s => "'" + String(s).replace(/'/g, "''") + "'"; // PowerShell single-quote
const shq = s => "'" + String(s).replace(/'/g, "'\\''") + "'"; // POSIX single-quote

// Linux: pkexec can't read binaries inside the (user-mounted) AppImage, so
// copy the agent to a temp file first — in a new private folder (mode 0700),
// so no other user can swap it before it runs as root.
function tempCopyOfAgent() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'advntp-'));
  const dst = path.join(dir, 'advntp-client');
  fs.copyFileSync(agentBinary(), dst, fs.constants.COPYFILE_EXCL);
  fs.chmodSync(dst, 0o755);
  return dst;
}

async function elevated(args) {
  const bin = agentBinary();
  if (isWin) {
    const argStr = args.map(a => (/\s/.test(a) ? `"${a}"` : a)).join(' ');
    const ps = `try { $p = Start-Process -FilePath ${psq(bin)} -ArgumentList ${psq(argStr)} -Verb RunAs -Wait -PassThru -WindowStyle Hidden; exit $p.ExitCode } catch { Write-Output $_.Exception.Message; exit 1223 }`;
    const r = await run('powershell.exe', ['-NoProfile', '-NonInteractive', '-Command', ps]);
    if (r.code === 1223) return { ok: false, error: 'Cancelled (administrator permission is needed).' };
    return r.code === 0 ? { ok: true } : { ok: false, error: r.out || `failed (exit ${r.code})` };
  }
  if (isLinux) {
    const tmp = tempCopyOfAgent();
    const r = await run('pkexec', [tmp, ...args]);
    fs.rmSync(path.dirname(tmp), { recursive: true, force: true });
    if (r.code === 126 || r.code === 127) return { ok: false, error: 'Cancelled, or pkexec is not available. In a terminal run: sudo advntp-client ' + args.join(' ') };
    return r.code === 0 ? { ok: true, out: r.out } : { ok: false, error: r.out || `failed (exit ${r.code})` };
  }
  if (isMac) {
    const cmd = [shq(bin), ...args.map(shq)].join(' ');
    const as = `do shell script "${cmd.replace(/\\/g, '\\\\').replace(/"/g, '\\"')}" with administrator privileges`;
    const r = await run('osascript', ['-e', as]);
    if (/User canceled|-128/.test(r.out)) return { ok: false, error: 'Cancelled.' };
    return r.code === 0 ? { ok: true, out: r.out } : { ok: false, error: r.out };
  }
  return { ok: false, error: 'unsupported OS' };
}

async function waitForSystemAgent(ms) {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    if (await trySystemAgent()) return true;
    await new Promise(r => setTimeout(r, 700));
  }
  return false;
}

// ---------- IPC ----------

ipcMain.handle('agent', async (_e, method, p, body) => {
  try {
    if (!agent.base) await connect();
    let r = await call(agent.base, agent.token, method, p, body).catch(() => null);
    if (!r) { // agent went away (service restarted / installed / removed)
      agent = { base: null, token: null, mode: null, child: agent.child };
      await connect();
      r = await call(agent.base, agent.token, method, p, body);
    }
    return r.ok ? { ok: true, data: r.data } : { ok: false, error: r.data.error || `HTTP ${r.status}` };
  } catch (e) {
    return { ok: false, error: e.message };
  }
});

ipcMain.handle('info', async () => ({
  platform: process.platform, mode: agent.mode, hostname: os.hostname(),
  canInstallService: isWin || isLinux || isMac, version: app.getVersion(),
}));

ipcMain.handle('installService', async () => {
  // Only a device whose registration is successful (it holds its key) may
  // become the system time client.
  try {
    const st = await call(agent.base, agent.token, 'GET', '/status');
    if (!st.ok || st.data.reg_status !== 'approved') {
      return { ok: false, error: 'Register this device first — it can become the system time client once the registration is successful.' };
    }
  } catch (_) {}
  const args = ['install-service'];
  if (fs.existsSync(userCfg())) args.push('-import', userCfg());
  const r = await elevated(args);
  if (!r.ok) return r;
  if (!(await waitForSystemAgent(20000))) return { ok: false, error: 'Installed, but the service did not answer yet. Try restarting the app.' };
  // The key now lives with the system service: remove the app's copy so the
  // device keeps exactly one key.
  try { fs.rmSync(userCfg(), { force: true }); } catch (_) {}
  return { ok: true };
});

ipcMain.handle('uninstallService', async () => {
  const r = await elevated(['uninstall-service']);
  if (!r.ok) return r;
  agent = { base: null, token: null, mode: null, child: null };
  await connect();
  return { ok: true };
});

ipcMain.handle('setClockOnce', async () => {
  if (!fs.existsSync(userCfg())) return { ok: false, error: 'Not registered yet.' };
  const r = await elevated(['sync', '-config', userCfg()]);
  if (!r.ok) return r;
  const m = (r.out || '').match(/Clock adjusted by ([^\n]+)/);
  return { ok: true, message: m ? 'Clock adjusted by ' + m[1] : 'Clock was already within 1 ms or so — nothing to change.' };
});

// Only web addresses leave the app (never file:, smb: or other schemes).
function openWebLink(url) {
  try {
    const u = new URL(String(url));
    if (u.protocol === 'https:' || u.protocol === 'http:') shell.openExternal(u.href);
  } catch (_) { /* not a URL */ }
}
ipcMain.handle('openExternal', (_e, url) => openWebLink(url));

// ---------- window ----------

function createWindow() {
  win = new BrowserWindow({
    width: 480, height: 780, minWidth: 400, minHeight: 600,
    backgroundColor: '#0d1117', autoHideMenuBar: true, title: 'Advanced Time Client',
    icon: nativeImage.createFromPath(path.join(__dirname, 'build', 'icon.png')),
    webPreferences: { preload: path.join(__dirname, 'preload.js'), contextIsolation: true, nodeIntegration: false, sandbox: true },
  });
  win.loadFile(path.join(__dirname, 'renderer', 'index.html'));
  win.webContents.setWindowOpenHandler(({ url }) => { openWebLink(url); return { action: 'deny' }; });
  // the window only ever shows the app's own page
  win.webContents.on('will-navigate', (e, url) => { e.preventDefault(); openWebLink(url); });
}

if (!app.requestSingleInstanceLock()) {
  app.quit();
} else {
  app.on('second-instance', () => { if (win) { if (win.isMinimized()) win.restore(); win.focus(); } });
  app.whenReady().then(async () => {
    migrateOldAppConfig();
    try { await connect(); } catch (e) { console.error(e); }
    createWindow();
  });
  app.on('window-all-closed', () => { stopChild(); app.quit(); });
  app.on('before-quit', stopChild);
}

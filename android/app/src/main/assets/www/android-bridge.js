// Android: gives the shared client screens (desktop/renderer) the same
// window.ntp API the desktop app's preload.js provides, backed by the Java
// bridge (window.AndroidBridge) and the time engine.
(function () {
  if (!window.AndroidBridge) return;
  let n = 0;
  const waiting = {};
  window.__ntpDone = (id, res) => { const f = waiting[id]; delete waiting[id]; if (f) f(res); };
  const agent = (method, path, body) => new Promise(resolve => {
    const id = 'c' + (++n);
    waiting[id] = resolve;
    AndroidBridge.agent(id, method, path, body === undefined ? '' : JSON.stringify(body));
  });
  const notHere = async () => ({ ok: false, error: 'Not available on Android.' });
  window.ntp = {
    agent,
    info: async () => JSON.parse(AndroidBridge.info()),
    installService: notHere,
    uninstallService: notHere,
    setClockOnce: notHere,
    openExternal: async url => AndroidBridge.openExternal(url),
    openAdmin: async (server, fingerprint) => AndroidBridge.openAdmin(server || '', fingerprint || ''),
  };
})();

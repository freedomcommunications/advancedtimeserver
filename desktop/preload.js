const { contextBridge, ipcRenderer } = require('electron');

contextBridge.exposeInMainWorld('ntp', {
  agent: (method, path, body) => ipcRenderer.invoke('agent', method, path, body),
  info: () => ipcRenderer.invoke('info'),
  installService: () => ipcRenderer.invoke('installService'),
  uninstallService: () => ipcRenderer.invoke('uninstallService'),
  setClockOnce: () => ipcRenderer.invoke('setClockOnce'),
  openExternal: url => ipcRenderer.invoke('openExternal', url),
});

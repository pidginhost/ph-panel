import { isDesktop } from "./runtime";
import type { FileManagerAPI, PreferencesAPI, ConnectionsAPI } from "./api";

let _fileAPI: FileManagerAPI | null = null;
let _prefsAPI: PreferencesAPI | null = null;
let _connsAPI: ConnectionsAPI | null = null;

export function getFileAPI(): FileManagerAPI {
  if (!_fileAPI) {
    if (isDesktop) {
      // Lazily import: desktop-api.ts calls Go through the Wails runtime,
      // which only the desktop build loads.
      const mod = await_import_desktop();
      _fileAPI = mod.desktopFileAPI;
    } else {
      throw new Error(
        "Web API requires a session. Use initWebSession() first.",
      );
    }
  }
  return _fileAPI!;
}

export function getPreferencesAPI(): PreferencesAPI {
  if (!_prefsAPI) {
    if (isDesktop) {
      const mod = await_import_desktop();
      _prefsAPI = mod.desktopPreferencesAPI;
    } else {
      throw new Error(
        "Web API requires a session. Use initWebSession() first.",
      );
    }
  }
  return _prefsAPI!;
}

export function getConnectionsAPI(): ConnectionsAPI {
  if (!_connsAPI) {
    if (isDesktop) {
      const mod = await_import_desktop();
      _connsAPI = mod.desktopConnectionsAPI;
    } else {
      throw new Error("Connections API is only available in desktop mode.");
    }
  }
  return _connsAPI!;
}

// Initialize web session APIs — called after session creation in web mode.
export function initWebSession(): void {
  const { createWebFileAPI, createWebPreferencesAPI } = await_import_web();
  _fileAPI = createWebFileAPI();
  _prefsAPI = createWebPreferencesAPI();
}

// Synchronous lazy imports — the modules are statically bundled but
// only accessed when first needed. Vite handles tree-shaking.
let _desktopMod: typeof import("./desktop-api") | null = null;
function await_import_desktop() {
  if (!_desktopMod) {
    _desktopMod = DesktopApiModule;
  }
  return _desktopMod;
}

let _webMod: typeof import("./web-api") | null = null;
function await_import_web() {
  if (!_webMod) {
    _webMod = WebApiModule;
  }
  return _webMod;
}

// Static imports — Vite will tree-shake the unused one in each build context
import * as DesktopApiModule from "./desktop-api";
import * as WebApiModule from "./web-api";

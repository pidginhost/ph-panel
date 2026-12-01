import { isDesktop } from "./runtime";
import type { DatabaseManagerAPI, PreferencesAPI, ConnectionsAPI } from "./api";

let _dbAPI: DatabaseManagerAPI | null = null;
let _prefsAPI: PreferencesAPI | null = null;
let _connsAPI: ConnectionsAPI | null = null;

export function getDatabaseAPI(): DatabaseManagerAPI {
  if (!_dbAPI) {
    if (isDesktop) {
      const mod = getDesktopModule();
      _dbAPI = mod.desktopDatabaseAPI;
    } else {
      throw new Error("Web API requires a session. Use initWebSession() first.");
    }
  }
  return _dbAPI!;
}

export function getPreferencesAPI(): PreferencesAPI {
  if (!_prefsAPI) {
    if (isDesktop) {
      const mod = getDesktopModule();
      _prefsAPI = mod.desktopPreferencesAPI;
    } else {
      throw new Error("Web API requires a session. Use initWebSession() first.");
    }
  }
  return _prefsAPI!;
}

export function getConnectionsAPI(): ConnectionsAPI {
  if (!_connsAPI) {
    if (isDesktop) {
      const mod = getDesktopModule();
      _connsAPI = mod.desktopConnectionsAPI;
    } else {
      throw new Error("Connections API is only available in desktop mode.");
    }
  }
  return _connsAPI!;
}

export function initWebSession(): void {
  const { createWebDatabaseAPI, createWebPreferencesAPI } = getWebModule();
  _dbAPI = createWebDatabaseAPI();
  _prefsAPI = createWebPreferencesAPI();
}

let _desktopMod: typeof import("./desktop-api") | null = null;
function getDesktopModule() {
  if (!_desktopMod) {
    _desktopMod = DesktopApiModule;
  }
  return _desktopMod;
}

let _webMod: typeof import("./web-api") | null = null;
function getWebModule() {
  if (!_webMod) {
    _webMod = WebApiModule;
  }
  return _webMod;
}

import * as DesktopApiModule from "./desktop-api";
import * as WebApiModule from "./web-api";

import { isDesktop } from "./runtime";
import type { DNSManagerAPI, PreferencesAPI, ConnectionsAPI } from "./api";

let _dnsAPI: DNSManagerAPI | null = null;
let _prefsAPI: PreferencesAPI | null = null;
let _connsAPI: ConnectionsAPI | null = null;

export function getDNSAPI(): DNSManagerAPI {
  if (!_dnsAPI) {
    if (isDesktop) {
      const mod = getDesktopModule();
      _dnsAPI = mod.createDesktopDNSAPI();
    } else {
      throw new Error("Web API requires a session. Use initWebSession() first.");
    }
  }
  return _dnsAPI!;
}

export function getPreferencesAPI(): PreferencesAPI {
  if (!_prefsAPI) {
    if (isDesktop) {
      const mod = getDesktopModule();
      _prefsAPI = mod.createDesktopPreferencesAPI();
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
      _connsAPI = mod.createDesktopConnectionsAPI();
    } else {
      throw new Error("Connections API is only available in desktop mode.");
    }
  }
  return _connsAPI!;
}

export function initWebSession(): void {
  const mod = getWebModule();
  _dnsAPI = mod.createWebDNSAPI();
  _prefsAPI = mod.createWebPreferencesAPI();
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

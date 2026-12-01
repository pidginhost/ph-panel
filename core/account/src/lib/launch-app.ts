import { apps as appsApi } from "./api/account";

export type LaunchAppResult =
  | { ok: true }
  | { ok: false; reason: "popup_blocked" | "no_url" | "no_session" | "error"; error?: unknown };

// launchAppWindow opens an app in a named tab and hands it the
// bootstrap JWT via a hidden form POST, so the token rides in the
// request body — never a query string, where it would land in browser
// history, server access logs, and Referer headers. Every launcher in
// the SPA must go through this helper; do not build `?token=` URLs.
export async function launchAppWindow(appName: string): Promise<LaunchAppResult> {
  // Open the target window synchronously in the click handler so
  // popup blockers treat it as user-initiated; the await below
  // severs the gesture chain otherwise. The window is *named* so
  // the form submit retargets it instead of opening another tab.
  const winName = "phpanel_app_" + appName.replace(/[^a-zA-Z0-9_]/g, "_");
  const launchWin = window.open("about:blank", winName);
  if (!launchWin) {
    return { ok: false, reason: "popup_blocked" };
  }
  try {
    // The app is a separate trust boundary. Detach it before navigation so a
    // compromised app cannot replace the panel tab through window.opener.
    launchWin.opener = null;
    const r = await appsApi.getSession(appName);
    if (!r.data) {
      launchWin.close();
      return { ok: false, reason: "no_session" };
    }
    const { token, app_url } = r.data;
    const appURL = parseAppURL(app_url);
    if (!appURL) {
      launchWin.close();
      return { ok: false, reason: "no_url" };
    }
    // Webmail authenticates against IMAP/SMTP directly with the
    // user's email password, so it has no use for the panel's
    // bootstrap JWT — point the pre-opened window at app_url.
    if (appName === "webmail") {
      launchWin.location.href = appURL.href;
      return { ok: true };
    }
    if (typeof token !== "string" || !token.trim()) {
      launchWin.close();
      return { ok: false, reason: "no_session" };
    }
    // CSP form-action on the panel must list every app origin or
    // this submit fails silently and the launch tab stays at
    // about:blank — see SecurityHeadersWithFormActions.
    const preferences = serializePanelPreferences(r.data.preferences);
    const form = document.createElement("form");
    form.method = "POST";
    form.action = appURL.href;
    form.target = winName;
    form.style.display = "none";
    const tok = document.createElement("input");
    tok.type = "hidden";
    tok.name = "token";
    tok.value = token;
    form.appendChild(tok);
    if (preferences) {
      const prefs = document.createElement("input");
      prefs.type = "hidden";
      prefs.name = "prefs";
      prefs.value = preferences;
      form.appendChild(prefs);
    }
    document.body.appendChild(form);
    form.submit();
    // Defer removal: a synchronous removeChild can cancel the
    // navigation task scheduled by submit() in some engines.
    setTimeout(() => form.remove(), 0);
    return { ok: true };
  } catch (err) {
    launchWin.close();
    return { ok: false, reason: "error", error: err };
  }
}

function serializePanelPreferences(preferences: Record<string, unknown> | undefined): string {
  if (!preferences) return "";
  const selected = {
    theme: preferences.theme,
    language: preferences.language,
  };
  if (selected.theme === undefined && selected.language === undefined) return "";
  return JSON.stringify(selected);
}

export function parseAppURL(
  raw: string,
  panelLocation = window.location.href,
): URL | null {
  if (!raw.trim()) return null;
  try {
    const panelURL = new URL(panelLocation);
    const url = new URL(raw, panelURL);
    if ((url.protocol !== "http:" && url.protocol !== "https:") || url.username || url.password) {
      return null;
    }
    if (panelURL.protocol === "https:" && url.protocol !== "https:") {
      return null;
    }
    return url;
  } catch {
    return null;
  }
}

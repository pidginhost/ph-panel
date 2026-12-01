// Web session state — tracks session ID, panel URL and expiry.
// Persisted in sessionStorage so page refreshes don't lose the session.

const STORAGE_KEY = "phpanel-fm-session";

interface StoredSession {
  sessionId: string;
  panelURL: string;
  expiresAt: string;
}

let _expiryTimer: ReturnType<typeof setTimeout> | null = null;

export function setWebSessionInfo(sessionId: string, panelURL: string, expiresAt: string) {
  const data: StoredSession = { sessionId, panelURL, expiresAt };
  sessionStorage.setItem(STORAGE_KEY, JSON.stringify(data));
  if (_expiryTimer) {
    clearTimeout(_expiryTimer);
    _expiryTimer = null;
  }
  if (sessionId) startExpiryTimer(expiresAt);
}

export function getStoredSession(): StoredSession | null {
  const raw = sessionStorage.getItem(STORAGE_KEY);
  if (!raw) return null;
  try {
    const data: StoredSession = JSON.parse(raw);
    // Check if already expired
    if (new Date(data.expiresAt).getTime() <= Date.now()) {
      return null;
    }
    return data;
  } catch {
    return null;
  }
}

export function getPanelURL(): string {
  try {
    const raw = sessionStorage.getItem(STORAGE_KEY);
    if (!raw) return "";
    return (JSON.parse(raw) as StoredSession).panelURL || "";
  } catch {
    return "";
  }
}

let _redirected = false;

export function redirectToPanel() {
  if (_redirected) return; // Prevent redirect loops
  _redirected = true;

  if (_expiryTimer) clearTimeout(_expiryTimer);
  const url = getPanelURL();
  sessionStorage.removeItem(STORAGE_KEY);

  if (url) {
    window.location.href = url;
  }
  // If no panel URL is known, stay on the page — don't redirect to "/" which causes a loop
}

function startExpiryTimer(expiresAt: string) {
  if (_expiryTimer) clearTimeout(_expiryTimer);
  const ms = new Date(expiresAt).getTime() - Date.now();
  if (ms > 0) {
    _expiryTimer = setTimeout(() => redirectToPanel(), ms);
  }
}

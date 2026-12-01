const STORAGE_KEY = "phpanel-db-session";

interface StoredSession {
  sessionId: string;
  panelURL: string;
  expiresAt: string;
}

let _redirected = false;

export function setWebSessionInfo(sessionId: string, panelURL: string, expiresAt: string): void {
  sessionStorage.setItem(STORAGE_KEY, JSON.stringify({ sessionId, panelURL, expiresAt }));
}

export function getStoredSession(): StoredSession | null {
  try {
    const raw = sessionStorage.getItem(STORAGE_KEY);
    if (!raw) return null;
    const stored = JSON.parse(raw) as StoredSession;
    if (stored.expiresAt && new Date(stored.expiresAt).getTime() <= Date.now()) {
      return null;
    }
    return stored;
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

export function redirectToPanel(): void {
  if (_redirected) return;
  _redirected = true;
  const url = getPanelURL();
  sessionStorage.removeItem(STORAGE_KEY);
  if (url) window.location.href = url;
}

const SESSION_KEY = "phpanel-dns-session";

interface SessionInfo {
  sessionId: string;
  panelUrl: string;
  expiresAt: string;
}

export function setWebSessionInfo(info: SessionInfo) {
  sessionStorage.setItem(SESSION_KEY, JSON.stringify(info));
}

export function getStoredSession(): SessionInfo | null {
  const raw = sessionStorage.getItem(SESSION_KEY);
  if (!raw) return null;
  try {
    const info = JSON.parse(raw) as SessionInfo;
    if (new Date(info.expiresAt) < new Date()) {
      return null;
    }
    return info;
  } catch {
    return null;
  }
}

export function getPanelURL(): string | null {
  try {
    const raw = sessionStorage.getItem(SESSION_KEY);
    if (!raw) return null;
    return (JSON.parse(raw) as SessionInfo).panelUrl || null;
  } catch {
    return null;
  }
}

export function redirectToPanel() {
  const panelURL = getPanelURL();
  sessionStorage.removeItem(SESSION_KEY);
  if (panelURL) {
    window.location.href = panelURL;
  }
}

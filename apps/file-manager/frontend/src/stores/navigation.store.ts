import { create } from "zustand";

interface NavigationState {
  history: string[];
  historyIndex: number;
  canGoBack: boolean;
  canGoForward: boolean;

  navigateTo: (path: string) => void;
  goBack: () => string | null;
  goForward: () => string | null;
  goUp: (currentPath: string) => string | null;
  reset: () => void;
}

export const useNavigationStore = create<NavigationState>((set, get) => ({
  history: [],
  historyIndex: -1,
  canGoBack: false,
  canGoForward: false,

  navigateTo: (path) => {
    const { history, historyIndex } = get();
    const next = history.slice(0, historyIndex + 1);
    next.push(path);
    set({
      history: next,
      historyIndex: next.length - 1,
      canGoBack: next.length > 1,
      canGoForward: false,
    });
  },

  goBack: () => {
    const { history, historyIndex } = get();
    if (historyIndex <= 0) return null;
    const idx = historyIndex - 1;
    set({
      historyIndex: idx,
      canGoBack: idx > 0,
      canGoForward: true,
    });
    return history[idx];
  },

  goForward: () => {
    const { history, historyIndex } = get();
    if (historyIndex >= history.length - 1) return null;
    const idx = historyIndex + 1;
    set({
      historyIndex: idx,
      canGoBack: true,
      canGoForward: idx < history.length - 1,
    });
    return history[idx];
  },

  goUp: (currentPath) => {
    const parts = currentPath.split("/").filter(Boolean);
    if (parts.length <= 0) return null;
    parts.pop();
    return parts.length > 0 ? "/" + parts.join("/") : "/";
  },

  reset: () =>
    set({
      history: [],
      historyIndex: -1,
      canGoBack: false,
      canGoForward: false,
    }),
}));

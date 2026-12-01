import { create } from "zustand";
import type { QueryTab } from "../lib/types";
import { getDatabaseAPI } from "../lib/client";

let tabCounter = 0;

function createTab(database: string): QueryTab {
  tabCounter++;
  const id = `tab-${Date.now()}-${tabCounter}`;
  return {
    id,
    title: `Query ${tabCounter}`,
    content: "SELECT 1;",
    database,
    result: null,
    error: null,
    isExecuting: false,
  };
}

interface QueryState {
  tabs: QueryTab[];
  activeTabId: string;

  addTab: (database?: string) => void;
  closeTab: (id: string) => void;
  setActiveTab: (id: string) => void;
  updateTabContent: (id: string, content: string) => void;
  updateTabDatabase: (id: string, database: string) => void;
  renameTab: (id: string, title: string) => void;
  executeQuery: (tabId: string) => Promise<void>;
  reset: () => void;
}

export const useQueryStore = create<QueryState>((set, get) => {
  const initialTab = createTab("");
  return {
    tabs: [initialTab],
    activeTabId: initialTab.id,

    addTab: (database) => {
      const tab = createTab(database || get().tabs.find((t) => t.id === get().activeTabId)?.database || "");
      set((state) => ({
        tabs: [...state.tabs, tab],
        activeTabId: tab.id,
      }));
    },

    closeTab: (id) => {
      set((state) => {
        const remaining = state.tabs.filter((t) => t.id !== id);
        if (remaining.length === 0) {
          tabCounter = 0;
          const newTab = createTab("");
          return { tabs: [newTab], activeTabId: newTab.id };
        }
        const activeTabId =
          state.activeTabId === id
            ? remaining[Math.max(0, remaining.length - 1)].id
            : state.activeTabId;
        return { tabs: remaining, activeTabId };
      });
    },

    setActiveTab: (id) => set({ activeTabId: id }),

    updateTabContent: (id, content) => {
      set((state) => ({
        tabs: state.tabs.map((t) => (t.id === id ? { ...t, content } : t)),
      }));
    },

    updateTabDatabase: (id, database) => {
      set((state) => ({
        tabs: state.tabs.map((t) => (t.id === id ? { ...t, database } : t)),
      }));
    },

    renameTab: (id, title) => {
      set((state) => ({
        tabs: state.tabs.map((t) => (t.id === id ? { ...t, title } : t)),
      }));
    },

    executeQuery: async (tabId) => {
      const tab = get().tabs.find((t) => t.id === tabId);
      if (!tab || !tab.content.trim()) return;

      set((state) => ({
        tabs: state.tabs.map((t) =>
          t.id === tabId ? { ...t, isExecuting: true, error: null, result: null } : t,
        ),
      }));

      try {
        const result = await getDatabaseAPI().executeQuery(tab.database, tab.content);
        set((state) => ({
          tabs: state.tabs.map((t) =>
            t.id === tabId ? { ...t, result, isExecuting: false } : t,
          ),
        }));
      } catch (err) {
        set((state) => ({
          tabs: state.tabs.map((t) =>
            t.id === tabId
              ? { ...t, error: err instanceof Error ? err.message : String(err), isExecuting: false }
              : t,
          ),
        }));
      }
    },

    reset: () => {
      tabCounter = 0;
      const tab = createTab("");
      set({ tabs: [tab], activeTabId: tab.id });
    },
  };
});

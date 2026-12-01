// Inbox client-side state.
//
// Tracks the currently selected mailbox (folder), the optionally opened
// thread, and a multi-select set of email IDs for bulk actions. Server data
// (folder lists, thread rows) lives in TanStack Query and is read via the
// hooks in useInboxQuery; this store is for UI-only state that does not
// belong on the server.

import { create } from "zustand";

export interface InboxState {
  currentMailboxId: string;
  selectedThreadId: string | null;
  selectedEmailIds: string[];
  setMailbox(id: string): void;
  selectThread(id: string | null): void;
  toggleSelection(id: string): void;
  removeSelection(ids: string[]): void;
  clearSelection(): void;
}

export const useInbox = create<InboxState>((set) => ({
  currentMailboxId: "mbox-inbox",
  selectedThreadId: null,
  selectedEmailIds: [],
  setMailbox: (id) =>
    set({ currentMailboxId: id, selectedThreadId: null, selectedEmailIds: [] }),
  selectThread: (id) => set({ selectedThreadId: id }),
  toggleSelection: (id) =>
    set((s) => ({
      selectedEmailIds: s.selectedEmailIds.includes(id)
        ? s.selectedEmailIds.filter((x) => x !== id)
        : [...s.selectedEmailIds, id],
    })),
  removeSelection: (ids) =>
    set((s) => {
      if (ids.length === 0 || s.selectedEmailIds.length === 0) return s;
      const drop = new Set(ids);
      const selectedEmailIds = s.selectedEmailIds.filter(
        (id) => !drop.has(id),
      );
      if (selectedEmailIds.length === s.selectedEmailIds.length) return s;
      return {
        selectedEmailIds,
      };
    }),
  clearSelection: () => set({ selectedEmailIds: [] }),
}));

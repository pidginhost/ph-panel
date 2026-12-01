// Settings client-side state.
//
// Phase 1 keeps all user-visible settings on the server (identities live in
// `webmail_identity`; display + keyboard preferences live in the
// `webmail_pref` key/value bag). The SPA reads them via `Pref/get` /
// `Identity/get` and writes them via the matching `*/set` methods, so no
// long-lived client store is required yet.
//
// This module exists as a stable import target for the few cross-feature
// pieces of UI state we already need (currently just the active settings
// section, surfaced via React Router). It is intentionally minimal so the
// next phase can grow it without churning import paths.

import { create } from "zustand";

export type SettingsSection = "identities" | "display" | "shortcuts";

export interface SettingsState {
  // lastVisitedSection is purely a UX hint: when the user navigates back to
  // /settings without a sub-path we can route them to the last panel they
  // were on. The route layer reads this through `useSettings(s => ...)`.
  lastVisitedSection: SettingsSection;
  setLastVisitedSection(section: SettingsSection): void;
}

export const useSettings = create<SettingsState>((set) => ({
  lastVisitedSection: "identities",
  setLastVisitedSection: (section) => set({ lastVisitedSection: section }),
}));

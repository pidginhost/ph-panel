// Auth client-side state.
//
// The server is the source of truth for session presence (the session and
// CSRF cookies, plus what `Session/login` and `Session/whoami` return). This
// store only caches a single, non-sensitive UI hint: the owner email of the
// currently signed-in user, so the chrome can render "you are signed in as
// X" without an extra round-trip on every render.
//
// We intentionally do NOT cache passwords, tokens, or any credential
// material in JS state — those live in HttpOnly cookies managed by the
// backend.

import { create } from "zustand";

export interface AuthState {
  ownerEmail: string | null;
  setOwnerEmail(value: string | null): void;
}

export const useAuth = create<AuthState>((set) => ({
  ownerEmail: null,
  setOwnerEmail: (value) => set({ ownerEmail: value }),
}));

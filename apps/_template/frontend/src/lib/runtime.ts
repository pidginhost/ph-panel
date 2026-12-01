// Wails v3 serves the desktop frontend from its own origin: the wails:
// scheme on macOS and Linux, http://wails.localhost on Windows.
export const isDesktop =
  typeof window !== "undefined" &&
  (window.location.protocol === "wails:" ||
    window.location.hostname === "wails.localhost");

export const runtime = {
  isDesktop,
  isWeb: !isDesktop,
} as const;

// The Wails runtime installs its drag, context menu and event handlers on
// import, so only the desktop build loads it.
export const wails = isDesktop ? import("@wailsio/runtime") : null;

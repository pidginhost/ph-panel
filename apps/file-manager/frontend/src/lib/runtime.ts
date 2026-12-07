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

const services = "github.com/pidginhost/ph-panel/apps/file-manager/internal/desktop";

// callService calls a method on a bound Go service, e.g. "FileService.ListDirectory".
// A Go error rejects with its message string, as it did under Wails v2.
export async function callService<T>(method: string, ...args: unknown[]): Promise<T> {
  const { Call } = await wails!;
  try {
    return await Call.ByName(`${services}.${method}`, ...args);
  } catch (err) {
    throw err instanceof Error ? err.message : err;
  }
}

// Pre-React theme bootstrap. Applies the cached light/dark choice to
// <html> before first paint so the very first frame matches the user's
// preference instead of flashing the default palette.
//
// Served as an external same-origin script (referenced from index.html)
// so it satisfies the strict `script-src 'self'` CSP -- an inline
// <script> would be blocked. It must stay tiny and dependency-free so it
// runs synchronously in <head> before the app bundle.
(function () {
  try {
    var cached = window.localStorage.getItem("webmail.theme.cache");
    var mode = cached || "system";
    var dark =
      mode === "dark" ||
      (mode === "system" &&
        window.matchMedia &&
        window.matchMedia("(prefers-color-scheme: dark)").matches);
    document.documentElement.classList.add(dark ? "dark" : "light");
    document.documentElement.style.colorScheme = dark ? "dark" : "light";
  } catch (e) {
    document.documentElement.classList.add("light");
  }
})();

// HTML mail body renderer.
//
// SECURITY-CRITICAL. Inbound HTML is rendered inside an iframe with the
// most restrictive sandbox (`sandbox=""`): no scripts, no same-origin, no
// top navigation, no popups. We never assign `innerHTML` in the parent
// document; the sanitised markup travels through the `srcDoc` attribute
// so the browser parses it in an isolated origin-less document.
//
// Two-stage cleaning happens upstream:
//   1. `sanitise()` runs DOMPurify with the STRICT_PROFILE allowlist.
//   2. `rewrite()` walks the parsed DOM to enforce target="_blank"
//      rel="noopener noreferrer" on links and to proxy or block remote
//      images according to `allowRemoteImages`.
//
// We size the iframe to its content via ResizeObserver on the inner
// documentElement so the parent scroll container does not nest a second
// scrollbar. `<base target="_blank">` makes any anchor open in a new tab.
//
// The body background is transparent and the colour scheme follows the
// app theme (read from the `dark` class the theme runtime puts on <html>),
// so a message blends into its themed card instead of rendering as a
// glaring white block in dark mode. Reading the class directly avoids
// coupling this security-critical leaf to the theme React context.

import { useMemo, useRef, useEffect } from "react";
import { sanitise, rewrite } from "@/lib/htmlsafe";

interface Props {
  html: string;
  allowRemoteImages: boolean;
}

// resolvedColorScheme reports whether the app is in dark mode so the
// iframe can request matching system colours. Defaults to light when the
// DOM is unavailable (SSR / tests).
function resolvedColorScheme(): "light" | "dark" {
  if (typeof document === "undefined") return "light";
  return document.documentElement.classList.contains("dark")
    ? "dark"
    : "light";
}

export function HtmlBody({ html, allowRemoteImages }: Props) {
  const safe = useMemo(
    () => rewrite(sanitise(html), { allowRemoteImages }),
    [html, allowRemoteImages],
  );
  const ref = useRef<HTMLIFrameElement | null>(null);

  useEffect(() => {
    const iframe = ref.current;
    if (!iframe?.contentDocument) return;
    const onResize = () => {
      const h = iframe.contentDocument?.documentElement.scrollHeight ?? 0;
      iframe.style.height = h + "px";
    };
    onResize();
    const root = iframe.contentDocument.documentElement;
    if (!root) return;
    // ResizeObserver is missing in some test environments (jsdom) and very
    // old browsers; fall back to a single sizing pass when unavailable.
    if (typeof ResizeObserver === "undefined") return;
    const obs = new ResizeObserver(onResize);
    obs.observe(root);
    return () => obs.disconnect();
  }, [safe]);

  const scheme = resolvedColorScheme();
  const srcDoc =
    '<!doctype html><html><head><base target="_blank">' +
    // color-scheme + transparent background MUST sit on <html>: the iframe's
    // canvas backdrop follows the root element, so putting it only on <body>
    // left a white backdrop in dark mode behind a transparent body.
    "<style>html,body{margin:0;max-width:100%;overflow-x:hidden;color-scheme:" +
    scheme +
    ";background:transparent}" +
    "*,*:before,*:after{box-sizing:border-box}" +
    "body{font:14px/1.6 system-ui,-apple-system,'Segoe UI',Roboto,sans-serif;padding:12px 14px;color:CanvasText;word-wrap:break-word;overflow-wrap:break-word}" +
    "img{max-width:100%;height:auto}a{color:LinkText;text-decoration:underline}" +
    "pre{max-width:100%;overflow-x:auto;white-space:pre;word-break:normal}" +
    "table{display:block;max-width:100%;overflow-x:auto}" +
    "blockquote{margin:0 0 .75em;padding-left:1em;border-left:3px solid GrayText;color:GrayText}</style>" +
    "</head><body>" +
    safe +
    "</body></html>";

  return (
    <iframe
      ref={ref}
      title="Message body"
      sandbox=""
      srcDoc={srcDoc}
      className="w-full min-w-0 max-w-full border-0"
    />
  );
}

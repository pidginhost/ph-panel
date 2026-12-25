// HTML mail sanitisation and rewriting.
//
// SECURITY-CRITICAL. Two stages:
//
//   1. sanitise() runs DOMPurify with the STRICT_PROFILE allowlist. This
//      drops <script>, <style>, inline style attributes, <iframe>, event
//      handlers, javascript: URLs, data: URLs, and anything else not on
//      the list. The output is still HTML.
//
//   2. rewrite() takes already-sanitised HTML and walks the parsed DOM via
//      DOMParser. We never use innerHTML on attacker-controlled markup; the
//      parse happens in an inert document, and we only call DOM APIs
//      (setAttribute, removeAttribute, querySelectorAll, outerHTML).
//
//      It forces target="_blank" rel="noopener noreferrer" on every <a>,
//      strips known tracking pixels, and either proxies remote <img> through
//      /api/img-proxy or blocks them according to the caller's preference.
//
// The split lets the caller cache the sanitised HTML and re-render with a
// different image policy without re-running DOMPurify.

import DOMPurify, { type Config } from "dompurify";

export const STRICT_PROFILE: Config = {
  ALLOWED_TAGS: [
    "p",
    "br",
    "b",
    "strong",
    "i",
    "em",
    "u",
    "a",
    "ul",
    "ol",
    "li",
    "blockquote",
    "h1",
    "h2",
    "h3",
    "h4",
    "h5",
    "h6",
    "pre",
    "code",
    "span",
    "div",
    "table",
    "tbody",
    "thead",
    "tr",
    "td",
    "th",
    "img",
    "hr",
  ],
  ALLOWED_ATTR: [
    "href",
    "src",
    "alt",
    "title",
    "cite",
    "colspan",
    "rowspan",
  ],
  ALLOWED_URI_REGEXP: /^(?:https?|mailto|cid):/i,
  FORBID_TAGS: [
    "script",
    "object",
    "embed",
    "iframe",
    "form",
    "input",
    "button",
    "style",
    "link",
    "meta",
  ],
  FORBID_ATTR: ["formaction", "srcdoc", "srcset"],
  ADD_ATTR: ["target"],
  ALLOW_ARIA_ATTR: false,
  ALLOW_DATA_ATTR: false,
};

DOMPurify.addHook("afterSanitizeAttributes", (node) => {
  if (!(node instanceof Element)) {
    return;
  }
  for (const attr of ["href", "src", "xlink:href", "action", "formaction"]) {
    const value = node.getAttribute(attr);
    if (value !== null && isBlockedURLValue(value)) {
      node.removeAttribute(attr);
    }
  }
});

// Known open-pixel / read-receipt hosts. Anything matching is stripped
// even when allowRemoteImages is true.
const TRACKING_HOSTS: ReadonlySet<string> = new Set([
  "t.mailtrack.io",
  "open.convertkit.com",
  "open.spy.tools",
]);

export function sanitise(input: string): string {
  if (typeof input !== "string") {
    throw new TypeError("sanitise: input must be a string");
  }
  return String(DOMPurify.sanitize(input, STRICT_PROFILE));
}

export interface RewriteOptions {
  allowRemoteImages: boolean;
}

// rewrite walks the parsed DOM. Input must already be sanitised by sanitise().
// We use DOMParser to obtain an inert document (no script execution, no
// resource fetches) and then traverse via DOM APIs. We never touch innerHTML.
export function rewrite(safeHtml: string, opts: RewriteOptions): string {
  if (typeof safeHtml !== "string") {
    throw new TypeError("rewrite: safeHtml must be a string");
  }
  const parsed = new DOMParser().parseFromString(safeHtml, "text/html");

  // Only images have a source. Quoted mail also passes through here
  // before the editor imports it into the application document.
  for (const el of parsed.querySelectorAll("[src]:not(img)")) {
    el.removeAttribute("src");
  }
  const anchors = parsed.querySelectorAll("a");
  for (const a of Array.from(anchors)) {
    const href = a.getAttribute("href");
    if (!href || !externalLink(href)) a.removeAttribute("href");
    a.setAttribute("target", "_blank");
    a.setAttribute("rel", "noopener noreferrer");
  }

  const images = parsed.querySelectorAll("img");
  for (const img of Array.from(images)) {
    img.removeAttribute("srcset");
    const src = img.getAttribute("src") ?? "";
    if (src === "") {
      continue;
    }
    if (src.startsWith("cid:")) {
      continue;
    }
    if (isBlockedURLValue(src) || isTracker(src) || !opts.allowRemoteImages) {
      img.removeAttribute("src");
      img.setAttribute("data-blocked", "1");
      continue;
    }
    img.setAttribute("src", `/api/img-proxy?u=${encodeURIComponent(src)}`);
  }

  return parsed.body.innerHTML;
}

// A popup leaves the sandbox. Never resolve a partial URL against the
// webmail page or let a message invoke a route on this host.
function externalLink(href: string): boolean {
  try {
    const url = new URL(href);
    if (url.protocol === "mailto:") return true;
    return (
      /^https?:\/\//i.test(href) &&
      url.hostname.replace(/\.$/, "") !== window.location.hostname.replace(/\.$/, "")
    );
  } catch {
    return false;
  }
}

function isTracker(src: string): boolean {
  try {
    return TRACKING_HOSTS.has(new URL(src).hostname);
  } catch {
    return false;
  }
}

function isBlockedURLValue(value: string): boolean {
  const normalized = normaliseURLForComparison(value);
  return (
    normalized.startsWith("javascript:") ||
    normalized.startsWith("vbscript:") ||
    normalized.startsWith("data:")
  );
}

function normaliseURLForComparison(value: string): string {
  const lower = value.trim().toLowerCase();
  let out = "";
  for (const ch of lower) {
    const code = ch.charCodeAt(0);
    if (code <= 0x1f || code === 0x7f || ch.trim() === "") {
      continue;
    }
    out += ch;
  }
  return out;
}

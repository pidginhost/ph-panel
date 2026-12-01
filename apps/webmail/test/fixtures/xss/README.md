# XSS test vectors

This directory holds ten HTML attack payloads used by the webmail HTML
sanitiser unit tests and the sandboxed-iframe component tests. Each
file is a single canonical vector; loading the file as `text/html`
inside an unsafe renderer would attempt to execute script. The
webmail sanitiser must neutralise every one of them.

## Source

All payloads are derived from the OWASP Foundation's
"XSS (Cross Site Scripting) Prevention Cheat Sheet" and the companion
"XSS Filter Evasion Cheat Sheet" maintained by the OWASP Cheat Sheet
Series project.

- XSS Filter Evasion Cheat Sheet: https://owasp.org/www-community/xss-filter-evasion-cheatsheet
- OWASP Cheat Sheet Series repository: https://github.com/OWASP/CheatSheetSeries

The OWASP Cheat Sheet Series is published under the Creative Commons
Attribution-ShareAlike 4.0 International license (CC BY-SA 4.0). The
strings reproduced here are the smallest possible illustrative
payloads and are used solely as defensive test fixtures.

## Index

| File                          | Vector                                                  |
|-------------------------------|---------------------------------------------------------|
| 01-basic-script.html          | Plain external `<script src=...>` injection.            |
| 02-img-onerror.html           | `<img onerror>` event handler with `String.fromCharCode`.|
| 03-img-javascript-uri.html    | `<img src="javascript:...">` URI scheme.                |
| 04-svg-onload.html            | `<svg onload>` event handler on inline SVG.             |
| 05-body-onload.html           | `<body onload>` event handler.                          |
| 06-iframe-src.html            | `<iframe src="javascript:...">` URI scheme.             |
| 07-anchor-javascript.html     | `<a href="javascript:...">` URI scheme.                 |
| 08-style-expression.html      | CSS `background-image: url(javascript:...)`.            |
| 09-input-onfocus.html         | `<input type=image src="javascript:...">`.              |
| 10-meta-refresh.html          | `<meta http-equiv=refresh url=javascript:...>`.         |

## Usage in tests

The sanitiser MUST:

1. Strip every `<script>` element and external script reference.
2. Drop every `on*` event handler attribute on every element.
3. Reject any `javascript:` (and `vbscript:`, `data:` for executable
   contexts) URI in `href`, `src`, and CSS `url()` positions.
4. Remove `<iframe>`, `<meta http-equiv>` and any other element that
   can navigate the host frame.
5. Strip inline `style` attributes that contain `expression(`,
   `javascript:` or similar dynamic constructs.

A passing sanitiser produces output that, when re-parsed in a browser,
contains zero executable script and zero references to the attack
URIs in dangerous positions.

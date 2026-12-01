// Builds the RFC 5322 MIME envelope the agent-locality Draft/set
// transports to the agent's draftimap wrapper.
//
// Shape contract (enforced by the agent in parseDraftHeaders):
//
//   - Exactly one `X-PHPanel-Draft-ID: <uuid>` header.
//   - One `X-PHPanel-Attachment-SHA256: <sha256>` per attachment,
//     in the same canonical (lowercase-hex, dedupe, first-seen)
//     order the SPA sends in the JSON `attachment_hashes` field.
//   - Standard envelope headers (From / To / Cc / Subject / Date /
//     MIME-Version) so a future SMTP send path can use the same
//     bytes as the canonical body.
//
// Attachment bytes are NOT included in this envelope. The agent
// stores them content-addressed under `.draft-blobs/<sha>` and the
// MIME multipart parts reference them via header-only stubs. This is
// the panel-builds-the-MIME interpretation of the D4 contract: the
// SPA assembles the envelope shell, but the bytes only ever travel
// through the `/dav-proxy/blob/<sha>` route.
//
// We keep the builder small and dependency-free: no `mimemessage`
// import, no quoted-printable encoding. The body fields the
// composer collects are already plain UTF-8; we wrap them in
// `text/plain; charset=utf-8` (when text is the only content) or a
// `multipart/alternative` of text + html parts. Attachments hang off
// the outer `multipart/mixed` envelope when present.

const CRLF = "\r\n";

export interface DraftMimeInput {
  draftId: string;
  identityEmail?: string | null;
  to: string[];
  cc: string[];
  bcc: string[];
  subject: string;
  bodyText: string;
  bodyHtml: string;
  // attachmentHashes is the canonical, deduped, lowercase-hex list
  // matching the JSON `attachment_hashes` field on Draft/set. The
  // builder emits one X-PHPanel-Attachment-SHA256 header per entry
  // and one stub multipart part per entry, in the same order.
  attachmentHashes: string[];
  // attachmentMeta maps a hash to its (filename, mime, size) so the
  // multipart stub parts carry a Content-Disposition: attachment;
  // filename=... line that a future SMTP send path can use to
  // reconstruct the user-visible filename. Hashes without a
  // matching entry get a generic `application/octet-stream` stub.
  attachmentMeta: Map<string, { filename: string; mime: string; size: number }>;
  // now is the current Date; injected so tests can pin the Date:
  // header to a deterministic value.
  now: Date;
}

export interface ParsedDraftAttachment {
  sha256: string;
  filename: string;
  mime: string;
  size: number;
}

export interface ParsedDraftMime {
  to: string[];
  cc: string[];
  bcc: string[];
  subject: string;
  bodyText: string;
  bodyHtml: string;
  attachments: ParsedDraftAttachment[];
}

/**
 * buildDraftMime returns the RFC 5322 envelope bytes (as a
 * Uint8Array so callers can pass it to a base64 encoder without
 * worrying about implicit UTF-16 conversion).
 *
 * The output always has exactly one X-PHPanel-Draft-ID header and
 * `attachmentHashes.length` X-PHPanel-Attachment-SHA256 headers in
 * the order supplied. Caller is responsible for canonicalising the
 * hash list before calling -- pass through `canonicaliseHashes`.
 */
export function buildDraftMime(in_: DraftMimeInput): Uint8Array {
  const text = encodeText(buildDraftMimeString(in_));
  return text;
}

/**
 * buildDraftMimeString returns the envelope as a string. Used by
 * unit tests so assertions can grep the wire format without going
 * back through TextDecoder.
 */
export function buildDraftMimeString(in_: DraftMimeInput): string {
  const boundaryMixed = makeBoundary("mixed", in_.draftId);
  const boundaryAlt = makeBoundary("alt", in_.draftId);
  const hasAttachments = in_.attachmentHashes.length > 0;
  const hasHtml = in_.bodyHtml.trim() !== "";

  const headers: string[] = [];
  headers.push("MIME-Version: 1.0");
  headers.push(`X-PHPanel-Draft-ID: ${in_.draftId}`);
  for (const h of in_.attachmentHashes) {
    headers.push(`X-PHPanel-Attachment-SHA256: ${h}`);
  }
  headers.push(`Date: ${rfc5322Date(in_.now)}`);
  if (in_.identityEmail && in_.identityEmail.trim() !== "") {
    headers.push(`From: ${foldHeader("From", in_.identityEmail.trim())}`);
  }
  if (in_.to.length > 0) {
    headers.push(`To: ${foldHeader("To", in_.to.join(", "))}`);
  }
  if (in_.cc.length > 0) {
    headers.push(`Cc: ${foldHeader("Cc", in_.cc.join(", "))}`);
  }
  if (in_.bcc.length > 0) {
    headers.push(`Bcc: ${foldHeader("Bcc", in_.bcc.join(", "))}`);
  }
  headers.push(`Subject: ${foldHeader("Subject", in_.subject)}`);

  if (hasAttachments) {
    headers.push(`Content-Type: multipart/mixed; boundary="${boundaryMixed}"`);
    const parts: string[] = [];
    parts.push(bodyPart(in_, boundaryAlt, hasHtml));
    for (const h of in_.attachmentHashes) {
      parts.push(attachmentStub(in_.attachmentMeta.get(h), h));
    }
    return (
      headers.join(CRLF) + CRLF + CRLF + assembleMultipart(boundaryMixed, parts)
    );
  }

  if (hasHtml) {
    headers.push(
      `Content-Type: multipart/alternative; boundary="${boundaryAlt}"`,
    );
    return (
      headers.join(CRLF) +
      CRLF +
      CRLF +
      assembleMultipart(boundaryAlt, [
        textPart(in_.bodyText),
        htmlPart(in_.bodyHtml),
      ])
    );
  }

  headers.push('Content-Type: text/plain; charset="utf-8"');
  headers.push("Content-Transfer-Encoding: 8bit");
  return headers.join(CRLF) + CRLF + CRLF + normalizeBody(in_.bodyText);
}

function bodyPart(
  in_: DraftMimeInput,
  boundaryAlt: string,
  hasHtml: boolean,
): string {
  if (!hasHtml) {
    return [
      'Content-Type: text/plain; charset="utf-8"',
      "Content-Transfer-Encoding: 8bit",
      "",
      normalizeBody(in_.bodyText),
    ].join(CRLF);
  }
  return [
    `Content-Type: multipart/alternative; boundary="${boundaryAlt}"`,
    "",
    assembleMultipart(boundaryAlt, [
      textPart(in_.bodyText),
      htmlPart(in_.bodyHtml),
    ]),
  ].join(CRLF);
}

function textPart(text: string): string {
  return [
    'Content-Type: text/plain; charset="utf-8"',
    "Content-Transfer-Encoding: 8bit",
    "",
    normalizeBody(text),
  ].join(CRLF);
}

function htmlPart(html: string): string {
  return [
    'Content-Type: text/html; charset="utf-8"',
    "Content-Transfer-Encoding: 8bit",
    "",
    normalizeBody(html),
  ].join(CRLF);
}

function attachmentStub(
  meta: { filename: string; mime: string; size: number } | undefined,
  sha256: string,
): string {
  const filename = safeHeaderValue(meta?.filename ?? sha256);
  const mime = safeMediaType(meta?.mime ?? "");
  const lines = [
    `Content-Type: ${mime}; name="${escapeQuoted(filename)}"`,
    `Content-Disposition: attachment; filename="${escapeQuoted(filename)}"`,
    `X-PHPanel-Attachment-SHA256: ${sha256}`,
  ];
  if (meta && Number.isFinite(meta.size) && meta.size >= 0) {
    lines.push(`X-PHPanel-Attachment-Size: ${Math.trunc(meta.size)}`);
  }
  lines.push(
    "Content-Transfer-Encoding: base64",
    "",
    // The stub carries no body bytes; the agent stores blob content
    // out-of-band at /home/<tenant>/.draft-blobs/<sha>. The SMTP send
    // path resolves the hash back into bytes before sending.
    "",
  );
  return lines.join(CRLF);
}

function assembleMultipart(boundary: string, parts: string[]): string {
  const out: string[] = [];
  for (const p of parts) {
    out.push(`--${boundary}`);
    out.push(p);
  }
  out.push(`--${boundary}--`);
  return out.join(CRLF) + CRLF;
}

function makeBoundary(tag: string, draftId: string): string {
  // RFC 2046 §5.1.1: boundary tokens are bounded to 70 chars and may
  // include ALPHA / DIGIT / a small punctuation set. The draft UUID
  // is unique per draft and stable per save, so anchoring the boundary
  // to it keeps two concurrent composes from colliding.
  return `phpanel-${tag}-${draftId}`;
}

function rfc5322Date(d: Date): string {
  // The agent only requires the header to be present and well-formed;
  // it does not parse the date. We emit a sortable, locale-free
  // representation so two Saves a second apart land in a deterministic
  // order if a future operator ever sorts the IMAP mailbox by Date.
  return d.toUTCString();
}

function foldHeader(name: string, value: string): string {
  // Very-long header values get hard-folded at 78 chars per RFC 5322
  // §2.2.3. Webmail's typical recipient list and subject lines are
  // short, so we keep the implementation minimal: fold only when the
  // combined "Name: value" line exceeds 78 chars and a space is
  // available to break on.
  value = safeHeaderValue(value);
  const prefix = `${name}: `;
  const max = 78;
  if (prefix.length + value.length <= max) return value;
  const out: string[] = [];
  let line = "";
  for (const word of value.split(/(\s+)/)) {
    if (line === "") {
      line = word;
      continue;
    }
    if (line.length + word.length + prefix.length > max) {
      out.push(line);
      line = word.trimStart();
    } else {
      line += word;
    }
  }
  if (line !== "") out.push(line);
  // Indent continuation lines with a single space so RFC 5322
  // unfolding hands the joined value back to the agent.
  return out.join(CRLF + " ");
}

function normalizeBody(s: string): string {
  // Normalise to CRLF line endings; RFC 5322 envelopes are
  // wire-format strict. Empty strings stay empty.
  return s.replace(/\r\n|\r|\n/g, CRLF);
}

function escapeQuoted(s: string): string {
  // RFC 2047 quoted-string escaping for filenames inside a header.
  // Replace backslash + quote; everything else can pass through.
  return safeHeaderValue(s).replace(/\\/g, "\\\\").replace(/"/g, '\\"');
}

function encodeText(s: string): Uint8Array {
  return new TextEncoder().encode(s);
}

/**
 * canonicaliseHashes lowercases + dedupes a multi-value SHA-256 list
 * while preserving first-seen order. Invalid entries (wrong length
 * or non-hex chars) throw so the caller surfaces them as an SPA bug
 * rather than sending malformed values to the agent.
 */
export function canonicaliseHashes(in_: Iterable<string>): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of in_) {
    const h = raw.trim().toLowerCase();
    if (!isValidSHA256(h)) {
      throw new Error(
        `canonicaliseHashes: invalid SHA-256 ${JSON.stringify(raw)}`,
      );
    }
    if (seen.has(h)) continue;
    seen.add(h);
    out.push(h);
  }
  return out;
}

function isValidSHA256(s: string): boolean {
  return /^[0-9a-f]{64}$/.test(s);
}

/**
 * parseDraftMimeString parses the limited MIME shape produced by
 * buildDraftMimeString. It is intentionally not a general-purpose
 * mail parser; it exists so agent-locality Draft/get can hydrate the
 * compose store from envelopes this SPA previously wrote.
 */
export function parseDraftMimeString(raw: string): ParsedDraftMime {
  const entity = parseEntity(raw);
  const parsed = parseEntityBody(entity);
  const topHashes = canonicaliseHashes(
    entity.headers.get("x-phpanel-attachment-sha256") ?? [],
  );
  const attachments = topHashes.map(
    (sha) =>
      parsed.attachments.get(sha) ?? {
        sha256: sha,
        filename: sha,
        mime: "application/octet-stream",
        size: 0,
      },
  );
  return {
    to: parseAddressList(entity.headers.get("to")?.[0] ?? ""),
    cc: parseAddressList(entity.headers.get("cc")?.[0] ?? ""),
    bcc: parseAddressList(entity.headers.get("bcc")?.[0] ?? ""),
    subject: entity.headers.get("subject")?.[0] ?? "",
    bodyText: parsed.bodyText,
    bodyHtml: parsed.bodyHtml,
    attachments,
  };
}

interface MimeEntity {
  headers: Map<string, string[]>;
  body: string;
}

interface ParsedBody {
  bodyText: string;
  bodyHtml: string;
  attachments: Map<string, ParsedDraftAttachment>;
}

function parseEntity(raw: string): MimeEntity {
  const normalized = normalizeBody(raw);
  const splitAt = normalized.indexOf(CRLF + CRLF);
  const head = splitAt >= 0 ? normalized.slice(0, splitAt) : normalized;
  const body = splitAt >= 0 ? normalized.slice(splitAt + 4) : "";
  const headers = new Map<string, string[]>();
  let current = "";
  for (const line of head.split(CRLF)) {
    if (line.startsWith(" ") || line.startsWith("\t")) {
      current += " " + line.trim();
      continue;
    }
    if (current !== "") addHeader(headers, current);
    current = line;
  }
  if (current !== "") addHeader(headers, current);
  return { headers, body };
}

function addHeader(headers: Map<string, string[]>, line: string): void {
  const idx = line.indexOf(":");
  if (idx <= 0) return;
  const name = line.slice(0, idx).trim().toLowerCase();
  const value = line.slice(idx + 1).trim();
  const values = headers.get(name) ?? [];
  values.push(value);
  headers.set(name, values);
}

function parseEntityBody(entity: MimeEntity): ParsedBody {
  const ct = parseContentType(entity.headers.get("content-type")?.[0] ?? "");
  if (ct.mediaType === "multipart/mixed") {
    return parseMixed(entity.body, ct.params.get("boundary") ?? "");
  }
  if (ct.mediaType === "multipart/alternative") {
    return parseAlternative(entity.body, ct.params.get("boundary") ?? "");
  }
  if (ct.mediaType === "text/html") {
    return {
      bodyText: "",
      bodyHtml: denormalizeBody(entity.body),
      attachments: new Map(),
    };
  }
  return {
    bodyText: denormalizeBody(entity.body),
    bodyHtml: "",
    attachments: new Map(),
  };
}

function parseMixed(body: string, boundary: string): ParsedBody {
  const out: ParsedBody = {
    bodyText: "",
    bodyHtml: "",
    attachments: new Map(),
  };
  if (boundary === "") return out;
  for (const partRaw of splitMultipart(body, boundary)) {
    const part = parseEntity(partRaw);
    const sha = part.headers.get("x-phpanel-attachment-sha256")?.[0] ?? "";
    if (isValidSHA256(sha)) {
      out.attachments.set(sha, attachmentFromPart(part, sha));
      continue;
    }
    const nested = parseEntityBody(part);
    if (nested.bodyText !== "") out.bodyText = nested.bodyText;
    if (nested.bodyHtml !== "") out.bodyHtml = nested.bodyHtml;
    for (const [h, meta] of nested.attachments) out.attachments.set(h, meta);
  }
  return out;
}

function parseAlternative(body: string, boundary: string): ParsedBody {
  const out: ParsedBody = {
    bodyText: "",
    bodyHtml: "",
    attachments: new Map(),
  };
  if (boundary === "") return out;
  for (const partRaw of splitMultipart(body, boundary)) {
    const part = parseEntity(partRaw);
    const ct = parseContentType(part.headers.get("content-type")?.[0] ?? "");
    if (ct.mediaType === "text/plain") {
      out.bodyText = denormalizeBody(part.body);
    } else if (ct.mediaType === "text/html") {
      out.bodyHtml = denormalizeBody(part.body);
    }
  }
  return out;
}

function splitMultipart(body: string, boundary: string): string[] {
  const marker = `--${boundary}`;
  const close = `${marker}--`;
  const out: string[] = [];
  let current: string[] | null = null;
  for (const line of body.split(CRLF)) {
    if (line === marker) {
      if (current !== null) out.push(current.join(CRLF));
      current = [];
      continue;
    }
    if (line === close) {
      if (current !== null) out.push(current.join(CRLF));
      break;
    }
    if (current !== null) current.push(line);
  }
  return out;
}

function attachmentFromPart(
  part: MimeEntity,
  sha256: string,
): ParsedDraftAttachment {
  const ct = parseContentType(part.headers.get("content-type")?.[0] ?? "");
  const cd = parseContentType(
    part.headers.get("content-disposition")?.[0] ?? "",
  );
  const rawSize = Number.parseInt(
    part.headers.get("x-phpanel-attachment-size")?.[0] ?? "",
    10,
  );
  const filename = cd.params.get("filename") ?? ct.params.get("name") ?? sha256;
  return {
    sha256,
    filename,
    mime: ct.mediaType !== "" ? ct.mediaType : "application/octet-stream",
    size: Number.isFinite(rawSize) && rawSize >= 0 ? rawSize : 0,
  };
}

function parseContentType(value: string): {
  mediaType: string;
  params: Map<string, string>;
} {
  const parts = value.split(";");
  const mediaType = safeMediaType(parts.shift() ?? "");
  const params = new Map<string, string>();
  for (const rawPart of parts) {
    const idx = rawPart.indexOf("=");
    if (idx <= 0) continue;
    const key = rawPart.slice(0, idx).trim().toLowerCase();
    const valuePart = rawPart.slice(idx + 1).trim();
    params.set(key, unquoteParam(valuePart));
  }
  return { mediaType, params };
}

function unquoteParam(value: string): string {
  if (value.startsWith('"') && value.endsWith('"')) {
    value = value.slice(1, -1);
  }
  return value.replace(/\\(["\\])/g, "$1");
}

function parseAddressList(value: string): string[] {
  const trimmed = value.trim();
  if (trimmed === "") return [];
  return trimmed
    .split(",")
    .map((item) => item.trim())
    .filter((item) => item !== "");
}

function safeHeaderValue(value: string): string {
  let out = "";
  let lastWasSpace = false;
  for (const ch of value) {
    const code = ch.charCodeAt(0);
    const isUnsafe =
      ch === "\r" ||
      ch === "\n" ||
      code === 0x7f ||
      (code < 0x20 && ch !== "\t");
    const next = isUnsafe || ch === "\t" ? " " : ch;
    if (next === " ") {
      if (!lastWasSpace) out += next;
      lastWasSpace = true;
      continue;
    }
    out += next;
    lastWasSpace = false;
  }
  return out.trim();
}

function safeMediaType(value: string): string {
  const cleaned = safeHeaderValue(value).toLowerCase();
  if (/^[a-z0-9!#$&^_.+-]+\/[a-z0-9!#$&^_.+-]+$/.test(cleaned)) {
    return cleaned;
  }
  return "application/octet-stream";
}

function denormalizeBody(s: string): string {
  return s.replace(/\r\n/g, "\n");
}

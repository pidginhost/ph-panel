// Header values of a reply, read from the message it answers. The live IMAP
// path and the index path disagree on the address shape, so the readers
// accept strings, arrays and objects.

function splitAddressList(raw: string): string[] {
  const out: string[] = [];
  let start = 0;
  let inQuote = false;
  let angleDepth = 0;

  for (let i = 0; i < raw.length; i += 1) {
    const ch = raw[i];
    if (ch === '"' && raw[i - 1] !== "\\") {
      inQuote = !inQuote;
    } else if (!inQuote && ch === "<") {
      angleDepth += 1;
    } else if (!inQuote && ch === ">" && angleDepth > 0) {
      angleDepth -= 1;
    } else if (!inQuote && angleDepth === 0 && ch === ",") {
      out.push(raw.slice(start, i));
      start = i + 1;
    }
  }

  out.push(raw.slice(start));
  return out;
}

function extractEmail(raw: string): string {
  const lt = raw.lastIndexOf("<");
  const gt = raw.indexOf(">", lt + 1);
  const candidate = lt >= 0 && gt > lt ? raw.slice(lt + 1, gt) : raw;
  return candidate.trim().replace(/^mailto:/i, "");
}

function hasHeaderBoundaryControl(value: string): boolean {
  return (
    value.includes("\r") || value.includes("\n") || value.includes("\u0000")
  );
}

function isUsableReplyAddress(value: string): boolean {
  return (
    value !== "" && value.includes("@") && !hasHeaderBoundaryControl(value)
  );
}

export function addressCandidates(value: unknown): string[] {
  if (typeof value === "string") {
    return splitAddressList(value)
      .map(extractEmail)
      .filter(isUsableReplyAddress);
  }
  if (Array.isArray(value)) {
    return value.flatMap(addressCandidates);
  }
  if (value && typeof value === "object") {
    const obj = value as { email?: unknown; address?: unknown };
    const email =
      typeof obj.email === "string"
        ? obj.email
        : typeof obj.address === "string"
          ? obj.address
          : "";
    return addressCandidates(email);
  }
  return [];
}

export function firstAddress(value: unknown): string {
  return addressCandidates(value)[0] ?? "";
}

// replySubject prefixes "Re: " unless the subject already carries one
// (case-insensitive), matching how mail clients keep a single Re:.
export function replySubject(subject: string | undefined): string {
  const s = subject?.trim() ?? "";
  if (/^re:/i.test(s)) return s;
  return `Re: ${s}`;
}

export function headerValue(value: unknown): string {
  if (typeof value !== "string") return "";
  const trimmed = value.trim();
  if (trimmed === "" || hasHeaderBoundaryControl(trimmed)) return "";
  return trimmed;
}

function referenceValues(value: unknown): string[] {
  if (Array.isArray(value)) return value.flatMap(referenceValues);
  const refs = headerValue(value);
  return refs ? refs.split(/\s+/).map(headerValue).filter(Boolean) : [];
}

export function buildReferences(references: unknown, messageID: unknown): string[] {
  const parts = referenceValues(references);
  const repliedTo = headerValue(messageID);
  if (repliedTo && parts[parts.length - 1] !== repliedTo) {
    parts.push(repliedTo);
  }
  return parts;
}

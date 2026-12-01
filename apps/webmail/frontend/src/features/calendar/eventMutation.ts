export type EventSetOperation = "create" | "update" | "destroy";

export interface EventRPCErrorWire {
  type?: string;
  title?: string;
  detail?: string;
}

export interface EventSetOut {
  created?: Record<string, unknown>;
  updated?: Record<string, unknown>;
  destroyed?: string[];
  not_created?: Record<string, EventRPCErrorWire>;
  not_updated?: Record<string, EventRPCErrorWire>;
  not_destroyed?: Record<string, EventRPCErrorWire>;
}

export function assertEventSetAccepted(
  body: EventSetOut,
  operation: EventSetOperation,
  id: string,
): void {
  const rejection = rejectionFor(body, operation, id);
  if (rejection) {
    throw new Error(eventRejectionMessage(rejection));
  }

  if (operation === "create" && !hasOwn(body.created, id)) {
    throw new Error("Event was not created");
  }
  if (operation === "update" && !hasOwn(body.updated, id)) {
    throw new Error("Event was not updated");
  }
  if (operation === "destroy" && !body.destroyed?.includes(id)) {
    throw new Error("Event was not deleted");
  }
}

export function formatEventInputValue(date: Date, allDay: boolean): string {
  return allDay ? formatLocalDate(date) : formatLocalDateTime(date);
}

export function convertEventInputValue(
  value: string,
  fromAllDay: boolean,
  toAllDay: boolean,
): string {
  return formatEventInputValue(
    parseEventInputValue(value, fromAllDay),
    toAllDay,
  );
}

export function eventInputValueToWire(value: string, allDay: boolean): string {
  const date = parseEventInputValue(value, allDay);
  return allDay ? formatLocalDate(date) : date.toISOString();
}

export function formatEventDateForWire(date: Date, allDay: boolean): string {
  return allDay ? formatLocalDate(date) : date.toISOString();
}

export function eventDraftRangeFromDateClick(
  date: Date,
  allDay: boolean,
): { start: Date; end: Date } {
  const start = new Date(date);
  const end = new Date(start);
  if (allDay) {
    end.setDate(end.getDate() + 1);
  } else {
    end.setHours(end.getHours() + 1);
  }
  return { start, end };
}

export function formatFullCalendarDate(wire: string, allDay: boolean): string {
  return allDay ? wire.slice(0, 10) : wire;
}

export function wireDateToDraftDate(wire: string, allDay: boolean): Date {
  if (allDay) return parseLocalDate(wire.slice(0, 10));
  const date = new Date(wire);
  if (Number.isNaN(date.getTime())) {
    throw new Error("Invalid event date");
  }
  return date;
}

function rejectionFor(
  body: EventSetOut,
  operation: EventSetOperation,
  id: string,
): EventRPCErrorWire | undefined {
  if (operation === "create") return body.not_created?.[id];
  if (operation === "update") return body.not_updated?.[id];
  return body.not_destroyed?.[id];
}

function eventRejectionMessage(rejection: EventRPCErrorWire): string {
  if (rejection.detail && rejection.title) {
    return `${rejection.title}: ${rejection.detail}`;
  }
  return (
    rejection.detail ||
    rejection.title ||
    rejection.type ||
    "Event change failed"
  );
}

function parseEventInputValue(value: string, allDay: boolean): Date {
  return allDay ? parseLocalDate(value) : parseLocalDateTime(value);
}

function parseLocalDate(value: string): Date {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value);
  if (!match) throw new Error("Invalid date");
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const date = new Date(year, month - 1, day);
  if (
    date.getFullYear() !== year ||
    date.getMonth() !== month - 1 ||
    date.getDate() !== day
  ) {
    throw new Error("Invalid date");
  }
  return date;
}

function parseLocalDateTime(value: string): Date {
  // Anchored, fixed-width \d{N} groups with a single optional tail: no
  // backtracking, so the detect-unsafe-regex ReDoS warning is a false
  // positive here.
  // eslint-disable-next-line security/detect-unsafe-regex
  const match = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2}))?$/.exec(
    value,
  );
  if (!match) throw new Error("Invalid date and time");
  const year = Number(match[1]);
  const month = Number(match[2]);
  const day = Number(match[3]);
  const hour = Number(match[4]);
  const minute = Number(match[5]);
  const second = Number(match[6] ?? "0");
  const date = new Date(year, month - 1, day, hour, minute, second);
  if (
    date.getFullYear() !== year ||
    date.getMonth() !== month - 1 ||
    date.getDate() !== day ||
    date.getHours() !== hour ||
    date.getMinutes() !== minute ||
    date.getSeconds() !== second
  ) {
    throw new Error("Invalid date and time");
  }
  return date;
}

function formatLocalDate(d: Date): string {
  return (
    d.getFullYear() + "-" + pad2(d.getMonth() + 1) + "-" + pad2(d.getDate())
  );
}

function formatLocalDateTime(d: Date): string {
  return (
    formatLocalDate(d) + "T" + pad2(d.getHours()) + ":" + pad2(d.getMinutes())
  );
}

function pad2(n: number): string {
  return n.toString().padStart(2, "0");
}

function hasOwn(
  record: Record<string, unknown> | undefined,
  key: string,
): boolean {
  return (
    record !== undefined && Object.prototype.hasOwnProperty.call(record, key)
  );
}

// ----- recurrence (RRULE) editor helpers -----
//
// The recurrence editor supports the common shapes: a frequency, an
// interval ("every N"), and an end condition (never / after N / on date).
// Anything outside that grammar (BYDAY, multiple parts, unknown FREQ) is
// preserved verbatim as a "custom" rule the UI shows read-only.

export type RecurrenceFreq =
  | "none"
  | "DAILY"
  | "WEEKLY"
  | "MONTHLY"
  | "YEARLY"
  | "custom";

export type RecurrenceEnd = "never" | "count" | "until";

export interface RecurrenceModel {
  freq: RecurrenceFreq;
  interval: number;
  end: RecurrenceEnd;
  count: number;
  until: string; // YYYY-MM-DD (local date input value)
  raw: string; // the verbatim rule, used when freq === "custom"
}

export const EMPTY_RECURRENCE: RecurrenceModel = {
  freq: "none",
  interval: 1,
  end: "never",
  count: 10,
  until: "",
  raw: "",
};

const KNOWN_FREQS: ReadonlySet<string> = new Set([
  "DAILY",
  "WEEKLY",
  "MONTHLY",
  "YEARLY",
]);
const SUPPORTED_RRULE_KEYS = new Set(["FREQ", "INTERVAL", "COUNT", "UNTIL"]);

// buildRRule turns the editor model into an RRULE value (without the
// "RRULE:" prefix). "none" yields "" (no recurrence); "custom" returns the
// untouched raw rule.
export function buildRRule(m: RecurrenceModel): string {
  if (m.freq === "none") return "";
  if (m.freq === "custom") return m.raw.trim();
  const parts = [`FREQ=${m.freq}`];
  const interval = positiveIntFromNumber(m.interval, 1);
  if (interval > 1) parts.push(`INTERVAL=${interval}`);
  if (m.end === "count") {
    parts.push(`COUNT=${positiveIntFromNumber(m.count, 1)}`);
  } else if (m.end === "until" && m.until) {
    const until = untilToWire(m.until);
    if (until) parts.push(`UNTIL=${until}`);
  }
  return parts.join(";");
}

// parseRRule maps an existing RRULE value back into the editor model. A
// rule using parts the editor cannot represent round-trips as "custom".
export function parseRRule(rrule: string | undefined): RecurrenceModel {
  const raw = normaliseRRule(rrule);
  if (raw === "") return { ...EMPTY_RECURRENCE };
  const parts = new Map<string, string>();
  for (const seg of raw.split(";")) {
    const eq = seg.indexOf("=");
    if (eq <= 0 || eq === seg.length - 1) {
      return { ...EMPTY_RECURRENCE, freq: "custom", raw };
    }
    const k = seg.slice(0, eq).trim().toUpperCase();
    const v = seg.slice(eq + 1).trim();
    if (!k || !v || parts.has(k)) {
      return { ...EMPTY_RECURRENCE, freq: "custom", raw };
    }
    parts.set(k, v);
  }
  const freq = (parts.get("FREQ") ?? "").toUpperCase();
  const recognised =
    KNOWN_FREQS.has(freq) &&
    [...parts.keys()].every((k) => SUPPORTED_RRULE_KEYS.has(k)) &&
    !(parts.has("COUNT") && parts.has("UNTIL"));
  if (!recognised) {
    return { ...EMPTY_RECURRENCE, freq: "custom", raw };
  }
  const interval = parsePositiveInt(parts.get("INTERVAL"));
  const count = parsePositiveInt(parts.get("COUNT"));
  const until = parts.has("UNTIL") ? untilFromWire(parts.get("UNTIL") ?? "") : "";
  if (
    (parts.has("INTERVAL") && interval === null) ||
    (parts.has("COUNT") && count === null) ||
    (parts.has("UNTIL") && until === "")
  ) {
    return { ...EMPTY_RECURRENCE, freq: "custom", raw };
  }
  const model: RecurrenceModel = {
    ...EMPTY_RECURRENCE,
    freq: freq as RecurrenceFreq,
    interval: interval ?? 1,
    raw,
  };
  if (parts.has("COUNT")) {
    model.end = "count";
    model.count = count ?? 1;
  } else if (parts.has("UNTIL")) {
    model.end = "until";
    model.until = until;
  }
  return model;
}

function normaliseRRule(rrule: string | undefined): string {
  const raw = (rrule ?? "").trim();
  return raw.replace(/^RRULE:/i, "").trim();
}

function positiveIntFromNumber(v: number, fallback: number): number {
  const n = Math.floor(v);
  return Number.isFinite(n) && n > 0 ? n : fallback;
}

function parsePositiveInt(v: string | undefined): number | null {
  if (v === undefined || !/^\d+$/.test(v)) return null;
  const n = Number(v);
  return Number.isSafeInteger(n) && n > 0 ? n : null;
}

// untilToWire converts a local YYYY-MM-DD into the iCalendar UTC form
// (end of that day) so the final occurrence is inclusive.
function untilToWire(localDate: string): string {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(localDate);
  const [, year, month, day] = m ?? [];
  if (!year || !month || !day || !isValidDateParts(year, month, day)) {
    return "";
  }
  return `${year}${month}${day}T235959Z`;
}

function untilFromWire(wire: string): string {
  // Anchored, fixed-width \d{N} groups with a single optional tail: no
  // backtracking, so the detect-unsafe-regex ReDoS warning is a false
  // positive here.
  // eslint-disable-next-line security/detect-unsafe-regex
  const m = /^(\d{4})(\d{2})(\d{2})(?:T\d{6}Z?)?$/.exec(wire);
  const [, year, month, day] = m ?? [];
  if (!year || !month || !day || !isValidDateParts(year, month, day)) {
    return "";
  }
  return `${year}-${month}-${day}`;
}

function isValidDateParts(year: string, month: string, day: string): boolean {
  const y = Number(year);
  const m = Number(month);
  const d = Number(day);
  const date = new Date(Date.UTC(y, m - 1, d));
  return (
    date.getUTCFullYear() === y &&
    date.getUTCMonth() === m - 1 &&
    date.getUTCDate() === d
  );
}

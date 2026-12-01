export type ViewKey = "month" | "week" | "day" | "agenda";

export const CALENDAR_VIEWS: Array<{
  key: ViewKey;
  label: string;
  path: string;
}> = [
  { key: "month", label: "Month", path: "/calendar" },
  { key: "week", label: "Week", path: "/calendar/week" },
  { key: "day", label: "Day", path: "/calendar/day" },
  { key: "agenda", label: "Agenda", path: "/calendar/agenda" },
];

export const VIEW_TO_FULLCALENDAR: Record<ViewKey, string> = {
  month: "dayGridMonth",
  week: "timeGridWeek",
  day: "timeGridDay",
  agenda: "listWeek",
};

export function viewFromParam(raw: string | undefined): ViewKey {
  switch (raw) {
    case "week":
    case "day":
    case "agenda":
      return raw;
    default:
      return "month";
  }
}

// FullCalendar 7 paints an event's background and border from one
// `color` and its text from `contrastColor`.
export interface CalendarEventColors {
  color?: string;
  contrastColor?: string;
}

const DARK_EVENT_TEXT = "#111827";
const LIGHT_EVENT_TEXT = "#ffffff";
const DARK_EVENT_TEXT_LUMINANCE = relativeLuminance({
  r: 0x11,
  g: 0x18,
  b: 0x27,
});
const LIGHT_EVENT_TEXT_LUMINANCE = 1;

export function calendarEventColors(
  calendarColor: string | undefined,
): CalendarEventColors {
  if (!calendarColor) return {};
  return {
    color: calendarColor,
    contrastColor: textColorForCalendarColor(calendarColor),
  };
}

export function textColorForCalendarColor(
  calendarColor: string | undefined,
): string | undefined {
  const rgb = parseHexColor(calendarColor);
  if (!rgb) return undefined;
  const backgroundLuminance = relativeLuminance(rgb);
  const darkContrast = contrastRatio(
    backgroundLuminance,
    DARK_EVENT_TEXT_LUMINANCE,
  );
  const lightContrast = contrastRatio(
    backgroundLuminance,
    LIGHT_EVENT_TEXT_LUMINANCE,
  );
  return darkContrast >= lightContrast ? DARK_EVENT_TEXT : LIGHT_EVENT_TEXT;
}

interface RGB {
  r: number;
  g: number;
  b: number;
}

function parseHexColor(color: string | undefined): RGB | null {
  const match = /^#([0-9a-fA-F]{6})$/.exec(color ?? "");
  const hex = match?.[1];
  if (!hex) return null;
  return {
    r: Number.parseInt(hex.slice(0, 2), 16),
    g: Number.parseInt(hex.slice(2, 4), 16),
    b: Number.parseInt(hex.slice(4, 6), 16),
  };
}

function relativeLuminance({ r, g, b }: RGB): number {
  return (
    0.2126 * linearChannel(r) +
    0.7152 * linearChannel(g) +
    0.0722 * linearChannel(b)
  );
}

function linearChannel(channel: number): number {
  const srgb = channel / 255;
  return srgb <= 0.03928
    ? srgb / 12.92
    : Math.pow((srgb + 0.055) / 1.055, 2.4);
}

function contrastRatio(a: number, b: number): number {
  const lighter = Math.max(a, b);
  const darker = Math.min(a, b);
  return (lighter + 0.05) / (darker + 0.05);
}

// Recurrence editor for the event modal. Covers the common RRULE shapes:
// frequency, interval ("every N"), and an end condition (never / after N
// occurrences / on a date). A rule the editor cannot represent (BYDAY,
// unknown FREQ, ...) arrives as freq === "custom" and is shown read-only so
// an edit elsewhere in the form never silently rewrites it.

import type {
  RecurrenceEnd,
  RecurrenceFreq,
  RecurrenceModel,
} from "./eventMutation";

const FREQ_OPTIONS: Array<{ value: RecurrenceFreq; label: string }> = [
  { value: "none", label: "Does not repeat" },
  { value: "DAILY", label: "Daily" },
  { value: "WEEKLY", label: "Weekly" },
  { value: "MONTHLY", label: "Monthly" },
  { value: "YEARLY", label: "Yearly" },
];

const fieldClass =
  "rounded-md border border-input bg-background px-2 py-1 text-sm text-foreground focus:border-ring focus:outline-none focus:ring-2 focus:ring-ring/30";

export function RecurrenceFields({
  value,
  onChange,
}: {
  value: RecurrenceModel;
  onChange: (next: RecurrenceModel) => void;
}) {
  const set = (patch: Partial<RecurrenceModel>) =>
    onChange({ ...value, ...patch });

  return (
    <fieldset className="space-y-2 rounded-md border border-border p-2">
      <legend className="px-1 text-xs font-medium text-muted-foreground">
        Repeat
      </legend>

      {value.freq === "custom" ? (
        <p className="text-sm text-muted-foreground">
          Custom recurrence rule (edit in a desktop calendar app):{" "}
          <code className="break-all text-xs">{value.raw}</code>
        </p>
      ) : (
        <div className="flex flex-wrap items-center gap-2">
          <select
            aria-label="Repeat frequency"
            value={value.freq}
            onChange={(e) =>
              set({ freq: e.target.value as RecurrenceFreq })
            }
            className={fieldClass}
          >
            {FREQ_OPTIONS.map((o) => (
              <option key={o.value} value={o.value}>
                {o.label}
              </option>
            ))}
          </select>

          {value.freq !== "none" && (
            <label className="flex items-center gap-1 text-sm text-muted-foreground">
              every
              <input
                type="number"
                min={1}
                aria-label="Repeat interval"
                value={value.interval}
                onChange={(e) =>
                  set({ interval: positiveIntegerInput(e.target.value) })
                }
                className={`${fieldClass} w-16`}
              />
              {intervalUnit(value.freq, value.interval)}
            </label>
          )}
        </div>
      )}

      {value.freq !== "none" && value.freq !== "custom" && (
        <div className="flex flex-wrap items-center gap-2">
          <select
            aria-label="Ends"
            value={value.end}
            onChange={(e) => set({ end: e.target.value as RecurrenceEnd })}
            className={fieldClass}
          >
            <option value="never">Ends never</option>
            <option value="count">Ends after</option>
            <option value="until">Ends on</option>
          </select>

          {value.end === "count" && (
            <label className="flex items-center gap-1 text-sm text-muted-foreground">
              <input
                type="number"
                min={1}
                aria-label="Occurrence count"
                value={value.count}
                onChange={(e) =>
                  set({ count: positiveIntegerInput(e.target.value) })
                }
                className={`${fieldClass} w-16`}
              />
              occurrences
            </label>
          )}

          {value.end === "until" && (
            <input
              type="date"
              aria-label="Repeat until"
              value={value.until}
              onChange={(e) => set({ until: e.target.value })}
              className={fieldClass}
            />
          )}
        </div>
      )}
    </fieldset>
  );
}

function intervalUnit(freq: RecurrenceFreq, interval: number): string {
  const plural = interval > 1;
  switch (freq) {
    case "DAILY":
      return plural ? "days" : "day";
    case "WEEKLY":
      return plural ? "weeks" : "week";
    case "MONTHLY":
      return plural ? "months" : "month";
    case "YEARLY":
      return plural ? "years" : "year";
    default:
      return "";
  }
}

function positiveIntegerInput(value: string): number {
  const n = Math.floor(Number(value));
  return Number.isFinite(n) && n > 0 ? n : 1;
}

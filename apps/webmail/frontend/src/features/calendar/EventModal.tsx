// Minimal Event/set modal for the Phase 4 calendar grid. The recurrence
// editor (single / series / future radios + BYDAY / EXDATE) lands in
// stage E2; v1 supports title / location / start / end / all-day.

import { useEffect, useLayoutEffect, useRef, useState } from "react";

import { call } from "@/lib/rpc";
import {
  assertEventSetAccepted,
  buildRRule,
  convertEventInputValue,
  eventInputValueToWire,
  formatEventInputValue,
  parseRRule,
  type EventSetOut,
  type RecurrenceModel,
} from "./eventMutation";
import { RecurrenceFields } from "./RecurrenceFields";
import type { CalendarWire } from "./useCalendars";

const FOCUSABLE_SELECTOR =
  'a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"])';

export interface EventModalDraft {
  // Optional event id; absent for "new event" flow.
  eventId?: string;
  etag?: string;
  calendarID: string;
  summary: string;
  location: string;
  start: Date;
  end: Date;
  allDay: boolean;
  // Existing RRULE (without the "RRULE:" prefix) when editing a recurring
  // series; absent for single events and the new-event flow.
  rrule?: string;
}

interface Props {
  draft: EventModalDraft;
  calendars: CalendarWire[];
  onClose: () => void;
  onSaved: () => void;
}

export function EventModal({ draft, calendars, onClose, onSaved }: Props) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [summary, setSummary] = useState(draft.summary);
  const [location, setLocation] = useState(draft.location);
  const [start, setStart] = useState(
    formatEventInputValue(draft.start, draft.allDay),
  );
  const [end, setEnd] = useState(
    formatEventInputValue(draft.end, draft.allDay),
  );
  const [allDay, setAllDay] = useState(draft.allDay);
  const [calendarID, setCalendarID] = useState(draft.calendarID);
  const [recurrence, setRecurrence] = useState<RecurrenceModel>(() =>
    parseRRule(draft.rrule),
  );
  const dialogRef = useRef<HTMLDivElement>(null);
  const titleInputRef = useRef<HTMLInputElement>(null);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;

  useEffect(() => {
    setSummary(draft.summary);
    setLocation(draft.location);
    setStart(formatEventInputValue(draft.start, draft.allDay));
    setEnd(formatEventInputValue(draft.end, draft.allDay));
    setAllDay(draft.allDay);
    setCalendarID(draft.calendarID);
    setRecurrence(parseRRule(draft.rrule));
  }, [draft]);

  // Modal a11y: Escape closes, Tab is trapped within the dialog, and focus
  // is restored to the invoking element on unmount.
  useLayoutEffect(() => {
    const active = document.activeElement;
    const previouslyFocused =
      active instanceof HTMLElement ? active : null;
    titleInputRef.current?.focus();

    function onKeyDown(e: KeyboardEvent) {
      const node = dialogRef.current;
      if (!node) return;
      if (e.key === "Escape") {
        e.stopPropagation();
        onCloseRef.current();
        return;
      }
      if (e.key !== "Tab") return;
      const focusables = node.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR);
      if (focusables.length === 0) return;
      const first = focusables[0]!;
      const last = focusables[focusables.length - 1]!;
      if (!node.contains(document.activeElement)) {
        e.preventDefault();
        first.focus();
        return;
      }
      if (e.shiftKey && document.activeElement === first) {
        e.preventDefault();
        last.focus();
      } else if (!e.shiftKey && document.activeElement === last) {
        e.preventDefault();
        first.focus();
      }
    }
    document.addEventListener("keydown", onKeyDown, true);
    return () => {
      document.removeEventListener("keydown", onKeyDown, true);
      if (previouslyFocused && document.contains(previouslyFocused)) {
        previouslyFocused.focus();
      }
    };
  }, []);

  async function save(e: React.FormEvent) {
    e.preventDefault();
    if (!summary.trim()) {
      setError("Title is required");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const startDate = eventInputValueToWire(start, allDay);
      const endDate = eventInputValueToWire(end, allDay);
      if (allDay) {
        if (endDate <= startDate) {
          throw new Error("End must be after start");
        }
      } else {
        const startComparable = new Date(startDate);
        const endComparable = new Date(endDate);
        if (
          Number.isNaN(startComparable.getTime()) ||
          Number.isNaN(endComparable.getTime())
        ) {
          throw new Error("Invalid event time");
        }
        if (!(endComparable > startComparable)) {
          throw new Error("End must be after start");
        }
      }
      const correlationID = "ui-" + Math.random().toString(36).slice(2, 10);
      const rrule = buildRRule(recurrence);
      if (draft.eventId) {
        const body = await call<EventSetOut>("Event/set", {
          calendar_id: calendarID,
          update: {
            [draft.eventId]: {
              mode: "series",
              if_match: draft.etag,
              summary: summary.trim(),
              location,
              dtstart: startDate,
              dtend: endDate,
              all_day: allDay,
              // Always send rrule on an explicit edit so the recurrence
              // editor can set, change, or clear ("") the rule. Drag/resize
              // (a different code path) omits it to preserve recurrence.
              rrule,
            },
          },
        });
        assertEventSetAccepted(body, "update", draft.eventId);
      } else {
        const body = await call<EventSetOut>("Event/set", {
          calendar_id: calendarID,
          create: {
            [correlationID]: {
              summary: summary.trim(),
              location,
              dtstart: startDate,
              dtend: endDate,
              all_day: allDay,
              rrule,
            },
          },
        });
        assertEventSetAccepted(body, "create", correlationID);
      }
      onSaved();
      onClose();
    } catch (err) {
      setError(errorMessage(err, "Could not save event"));
    } finally {
      setBusy(false);
    }
  }

  async function destroy() {
    if (!draft.eventId) {
      onClose();
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const body = await call<EventSetOut>("Event/set", {
        calendar_id: calendarID,
        destroy: [draft.eventId],
      });
      assertEventSetAccepted(body, "destroy", draft.eventId);
      onSaved();
      onClose();
    } catch (err) {
      setError(errorMessage(err, "Could not delete event"));
      setBusy(false);
    }
  }

  function toggleAllDay(next: boolean) {
    let nextStart: string;
    let nextEnd: string;
    try {
      nextStart = convertEventInputValue(start, allDay, next);
      nextEnd = convertEventInputValue(end, allDay, next);
    } catch (err) {
      setError(errorMessage(err, "Invalid event time"));
      return;
    }
    setStart(nextStart);
    setEnd(nextEnd);
    setAllDay(next);
  }

  return (
    <div
      ref={dialogRef}
      role="dialog"
      aria-modal="true"
      aria-labelledby="event-modal-title"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
      className="fixed inset-0 z-50 flex items-center justify-center bg-foreground/40 p-4"
    >
      <form
        onSubmit={save}
        className="w-full max-w-md space-y-3 rounded-xl border border-border bg-card p-4 text-card-foreground shadow-xl"
      >
        <h2 id="event-modal-title" className="text-base font-semibold">
          {draft.eventId ? "Edit event" : "New event"}
        </h2>
        <label className="block">
          <span className="text-sm">Title</span>
          <input
            ref={titleInputRef}
            value={summary}
            onChange={(e) => setSummary(e.target.value)}
            className="mt-1 block w-full rounded-md border border-input bg-background px-2 py-1 text-foreground focus:border-ring focus:outline-none focus:ring-2 focus:ring-ring/30"
          />
        </label>
        <label className="block">
          <span className="text-sm">Calendar</span>
          <select
            value={calendarID}
            onChange={(e) => setCalendarID(e.target.value)}
            className="mt-1 block w-full rounded-md border border-input bg-background px-2 py-1 text-foreground focus:border-ring focus:outline-none focus:ring-2 focus:ring-ring/30"
            disabled={!!draft.eventId}
          >
            {calendars.map((c) => (
              <option key={c.id} value={c.id}>
                {c.name}
              </option>
            ))}
          </select>
        </label>
        <label className="block">
          <span className="text-sm">Location</span>
          <input
            value={location}
            onChange={(e) => setLocation(e.target.value)}
            className="mt-1 block w-full rounded-md border border-input bg-background px-2 py-1 text-foreground focus:border-ring focus:outline-none focus:ring-2 focus:ring-ring/30"
          />
        </label>
        <div className="grid grid-cols-2 gap-2">
          <label className="block">
            <span className="text-sm">Start</span>
            <input
              type={allDay ? "date" : "datetime-local"}
              value={start}
              onChange={(e) => setStart(e.target.value)}
              className="mt-1 block w-full rounded-md border border-input bg-background px-2 py-1 text-foreground focus:border-ring focus:outline-none focus:ring-2 focus:ring-ring/30"
            />
          </label>
          <label className="block">
            <span className="text-sm">End</span>
            <input
              type={allDay ? "date" : "datetime-local"}
              value={end}
              onChange={(e) => setEnd(e.target.value)}
              className="mt-1 block w-full rounded-md border border-input bg-background px-2 py-1 text-foreground focus:border-ring focus:outline-none focus:ring-2 focus:ring-ring/30"
            />
          </label>
        </div>
        <label className="flex items-center gap-2 text-sm">
          <input
            type="checkbox"
            checked={allDay}
            onChange={(e) => toggleAllDay(e.target.checked)}
          />
          All day
        </label>
        <RecurrenceFields value={recurrence} onChange={setRecurrence} />
        {error && (
          <p role="alert" className="text-sm text-destructive">
            {error}
          </p>
        )}
        <div className="flex justify-between pt-2">
          {draft.eventId ? (
            <button
              type="button"
              onClick={destroy}
              disabled={busy}
              className="rounded-md border border-border px-3 py-1 text-sm text-destructive transition hover:bg-muted disabled:opacity-50"
            >
              Delete
            </button>
          ) : (
            <span />
          )}
          <div className="flex gap-2">
            <button
              type="button"
              onClick={onClose}
              disabled={busy}
              className="rounded border px-3 py-1 text-sm disabled:opacity-50"
            >
              Cancel
            </button>
            <button
              type="submit"
              disabled={busy}
              className="rounded bg-primary px-3 py-1 text-sm text-primary-foreground hover:bg-primary/90 disabled:opacity-50"
            >
              {busy ? "Saving…" : "Save"}
            </button>
          </div>
        </div>
      </form>
    </div>
  );
}

function errorMessage(err: unknown, fallback: string): string {
  return err instanceof Error && err.message ? err.message : fallback;
}

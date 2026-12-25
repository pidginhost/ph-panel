import { useEffect, useMemo, useRef, useState } from "react";
import { Link, useParams } from "react-router";
import FullCalendar, {
  type CalendarRef,
  type DateClickInfo,
  type DateSelectInfo,
  type DatesSetInfo,
  type EventApi,
  type EventClickInfo,
  type EventDropInfo,
  type EventInput,
  type EventResizeDoneInfo,
} from "@fullcalendar/react";
import dayGridPlugin from "@fullcalendar/react/daygrid";
import timeGridPlugin from "@fullcalendar/react/timegrid";
import listPlugin from "@fullcalendar/react/list";
import interactionPlugin from "@fullcalendar/react/interaction";
import classicThemePlugin from "@fullcalendar/react/themes/classic";
import {
  type QueryClient,
  type QueryKey,
  useQueryClient,
} from "@tanstack/react-query";
import clsx from "clsx";

import { call } from "@/lib/rpc";
import {
  CALENDAR_VIEWS,
  VIEW_TO_FULLCALENDAR,
  calendarEventColors,
  viewFromParam,
} from "./calendarPresentation";
import {
  assertEventSetAccepted,
  eventDraftRangeFromDateClick,
  formatEventDateForWire,
  formatFullCalendarDate,
  type EventSetOut,
  wireDateToDraftDate,
} from "./eventMutation";
import { EventModal, type EventModalDraft } from "./EventModal";
import {
  type EventInstanceWire,
  type EventQueryOut,
  useCalendars,
  useEvents,
} from "./useCalendars";

export default function Calendar() {
  const params = useParams();
  const view = viewFromParam(params.view);
  const fullCalendarView = VIEW_TO_FULLCALENDAR[view];
  const calendarRef = useRef<CalendarRef | null>(null);
  const calendarsQuery = useCalendars();
  const calendars = calendarsQuery.data ?? [];
  const calendarIDs = useMemo(() => calendars.map((c) => c.id), [calendars]);
  const [range, setRange] = useState<{ start: Date | null; end: Date | null }>({
    start: null,
    end: null,
  });
  const eventsQuery = useEvents({
    calendarIDs,
    start: range.start,
    end: range.end,
  });
  const qc = useQueryClient();
  const [draft, setDraft] = useState<EventModalDraft | null>(null);
  const [viewStart, setViewStart] = useState<Date | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const loadError = calendarsQuery.isError
    ? "Couldn’t load calendars."
    : eventsQuery.isError
      ? "Couldn’t load events."
      : null;

  useEffect(() => {
    const api = calendarRef.current?.getApi();
    if (!api || api.view.type === fullCalendarView) return;
    api.changeView(fullCalendarView);
  }, [fullCalendarView]);

  const colorByCalendar = useMemo(() => {
    const out = new Map<string, string>();
    for (const c of calendars) out.set(c.id, c.color);
    return out;
  }, [calendars]);

  const fcEvents: EventInput[] = useMemo(() => {
    return (eventsQuery.data?.list ?? []).map((ins) => ({
      id: `${ins.event_id}:${ins.recurrence_key}`,
      title: ins.summary || "(no title)",
      start: formatFullCalendarDate(ins.starts_at, ins.all_day),
      end: formatFullCalendarDate(ins.ends_at, ins.all_day),
      allDay: ins.all_day,
      editable: ins.recurrence_key === "master",
      ...calendarEventColors(colorByCalendar.get(ins.calendar_id)),
      extendedProps: {
        eventId: ins.event_id,
        recurrenceKey: ins.recurrence_key,
        etag: ins.etag,
      },
    }));
  }, [eventsQuery.data, colorByCalendar]);

  const firstCalendar = calendars[0];

  // monthInputValue feeds the <input type="month"> jump control. It tracks
  // the view's current period start (not the visible range start, which in
  // month view spills into the neighbouring month).
  const monthInputValue = viewStart
    ? `${viewStart.getFullYear()}-${String(viewStart.getMonth() + 1).padStart(2, "0")}`
    : "";

  function jumpToMonth(value: string) {
    const [y, m] = value.split("-").map(Number);
    if (!y || !m) return;
    calendarRef.current?.getApi().gotoDate(new Date(y, m - 1, 1));
  }

  // createEvent opens the editor with a fresh draft anchored to the next
  // top of the hour for a one-hour slot. Gives the calendar a discoverable
  // "new event" affordance instead of relying on drag-to-select alone.
  function createEvent() {
    if (!firstCalendar) return;
    const start = new Date();
    start.setMinutes(0, 0, 0);
    start.setHours(start.getHours() + 1);
    const end = new Date(start);
    end.setHours(end.getHours() + 1);
    setDraft({
      calendarID: firstCalendar.id,
      summary: "",
      location: "",
      start,
      end,
      allDay: false,
    });
  }

  return (
    <div className="flex h-full min-h-0 bg-background text-foreground">
      <aside className="flex w-60 shrink-0 flex-col border-r border-border bg-card">
        <div className="border-b border-border p-3">
          <button
            type="button"
            onClick={createEvent}
            disabled={!firstCalendar}
            title={
              firstCalendar ? "Create event" : "No calendar available yet"
            }
            className="flex w-full items-center justify-center gap-1.5 rounded-lg bg-primary px-3 py-2 text-sm font-medium text-primary-foreground shadow-sm transition hover:bg-primary/90 disabled:opacity-50"
          >
            <span aria-hidden="true" className="text-base leading-none">
              +
            </span>
            Create event
          </button>
        </div>
        <div className="flex-1 overflow-y-auto p-3">
          <h2 className="px-1 pb-2 text-[11px] font-semibold uppercase tracking-wider text-muted-foreground">
            Calendars
          </h2>
          {calendars.length === 0 ? (
            <p className="px-1 text-sm text-muted-foreground">
              No calendars yet.
            </p>
          ) : (
            <ul className="space-y-0.5">
              {calendars.map((c) => (
                <li
                  key={c.id}
                  className="flex items-center gap-2 rounded-md px-1 py-1.5 text-sm"
                >
                  <span
                    aria-hidden="true"
                    className="size-3 shrink-0 rounded-full ring-1 ring-black/10"
                    style={{ backgroundColor: c.color }}
                  />
                  <span className="min-w-0 truncate text-foreground/90">
                    {c.name}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </div>
      </aside>
      <div className="flex min-h-0 min-w-0 flex-1 flex-col">
        <header className="flex shrink-0 items-center justify-between gap-2 border-b border-border px-4 py-2">
          <div className="flex items-center gap-3">
            <h1 className="text-base font-semibold">Calendar</h1>
            <input
              type="month"
              aria-label="Jump to month"
              value={monthInputValue}
              onChange={(e) => jumpToMonth(e.target.value)}
              className="rounded-md border border-border bg-background px-2 py-1 text-sm text-foreground focus:border-ring focus:outline-none"
            />
          </div>
          <nav aria-label="Calendar views" className="flex gap-1">
            {CALENDAR_VIEWS.map((item) => (
              <Link
                key={item.key}
                to={item.path}
                aria-current={item.key === view ? "page" : undefined}
                className={clsx(
                  "rounded px-2 py-1 text-sm transition",
                  item.key === view
                    ? "bg-primary text-primary-foreground"
                    : "border border-border hover:bg-muted",
                )}
              >
                {item.label}
              </Link>
            ))}
          </nav>
        </header>
        {(loadError || actionError) && (
          <div
            role="alert"
            className="flex shrink-0 items-center justify-between gap-2 border-b border-destructive/30 bg-destructive/10 px-4 py-2 text-sm text-destructive"
          >
            <span>{loadError ?? actionError}</span>
            {actionError && !loadError && (
              <button
                type="button"
                onClick={() => setActionError(null)}
                aria-label="Dismiss"
                className="rounded px-2 py-0.5 text-xs font-medium hover:bg-destructive/20"
              >
                Dismiss
              </button>
            )}
          </div>
        )}
        {eventsQuery.data?.incomplete && (
          <p
            role="status"
            className="shrink-0 border-b border-border bg-muted px-4 py-2 text-sm text-foreground"
          >
            Not every event is shown. An event repeats too often or holds too
            much text.
          </p>
        )}
        <div className="min-h-0 flex-1 overflow-hidden p-2">
          <FullCalendar
            ref={calendarRef}
            plugins={[
              dayGridPlugin,
              timeGridPlugin,
              listPlugin,
              interactionPlugin,
              classicThemePlugin,
            ]}
            initialView={fullCalendarView}
            headerToolbar={{
              left: "prev,next today",
              center: "title",
              right: "",
            }}
            height="100%"
            buttonClass="wm-fc-button"
            buttonGroupClass="wm-fc-button-group"
            dayHeaderInnerClass="wm-fc-heading"
            allDayHeaderInnerClass="wm-fc-heading"
            listDayHeaderInnerClass="wm-fc-heading"
            dayCellClass="wm-fc-day"
            views={{
              dayGrid: { eventClass: "wm-fc-event" },
              timeGrid: { eventClass: "wm-fc-event" },
              // Keep the full range visible when several weeks share a month.
              week: {
                titleFormat: { year: "numeric", month: "short", day: "numeric" },
              },
            }}
            events={fcEvents}
            editable={calendars.length > 0}
            selectable={calendars.length > 0}
            select={onSelect}
            dateClick={onDateClick}
            eventClick={onEventClick}
            eventDrop={onEventDrop}
            eventResize={onEventResize}
            datesSet={onDatesSet}
          />
        </div>
      </div>
      {draft && (
        <EventModal
          draft={draft}
          calendars={calendars}
          onClose={() => setDraft(null)}
          onSaved={() => {
            qc.invalidateQueries({ queryKey: ["calendar"] });
          }}
        />
      )}
    </div>
  );

  function onDatesSet(arg: DatesSetInfo) {
    setRange({ start: arg.start, end: arg.end });
    setViewStart(arg.view.currentStart);
  }

  function onSelect(arg: DateSelectInfo) {
    const first = calendars[0];
    if (!first) return;
    setDraft({
      calendarID: first.id,
      summary: "",
      location: "",
      start: arg.start,
      end: arg.end,
      allDay: arg.allDay,
    });
  }

  // onDateClick opens the editor for a single clicked day/slot, the
  // discoverable path to a new event (drag-to-select still works too).
  // All-day clicks span the day; timed clicks default to a one-hour slot.
  function onDateClick(arg: DateClickInfo) {
    const first = calendars[0];
    if (!first) return;
    const { start, end } = eventDraftRangeFromDateClick(arg.date, arg.allDay);
    setDraft({
      calendarID: first.id,
      summary: "",
      location: "",
      start,
      end,
      allDay: arg.allDay,
    });
  }

  function onEventClick(arg: EventClickInfo) {
    const instance = instanceForEvent(eventsQuery.data?.list ?? [], arg.event);
    if (!instance || instance.recurrence_key !== "master") return;
    setDraft({
      eventId: instance.event_id,
      etag: instance.etag,
      calendarID: instance.calendar_id,
      summary: instance.summary,
      location: instance.location ?? "",
      start: wireDateToDraftDate(instance.starts_at, instance.all_day),
      end: wireDateToDraftDate(instance.ends_at, instance.all_day),
      allDay: instance.all_day,
      rrule: instance.rrule,
    });
  }

  async function onEventDrop(arg: EventDropInfo) {
    await persistEventTimeChange(arg.event, arg.revert);
  }

  async function onEventResize(arg: EventResizeDoneInfo) {
    await persistEventTimeChange(arg.event, arg.revert);
  }

  async function persistEventTimeChange(event: EventApi, revert: () => void) {
    const instance = instanceForEvent(eventsQuery.data?.list ?? [], event);
    if (
      !instance ||
      instance.recurrence_key !== "master" ||
      !instance.etag ||
      !event.start ||
      !event.end
    ) {
      revert();
      return;
    }

    const nextStart = formatEventDateForWire(event.start, event.allDay);
    const nextEnd = formatEventDateForWire(event.end, event.allDay);
    const rollback = optimisticallyUpdateEventTime(
      qc,
      instance.event_id,
      instance.recurrence_key,
      nextStart,
      nextEnd,
      event.allDay,
    );

    try {
      const body = await call<EventSetOut>("Event/set", {
        calendar_id: instance.calendar_id,
        update: {
          [instance.event_id]: {
            mode: "series",
            if_match: instance.etag,
            dtstart: nextStart,
            dtend: nextEnd,
            all_day: event.allDay,
          },
        },
      });
      assertEventSetAccepted(body, "update", instance.event_id);
      setActionError(null);
      qc.invalidateQueries({ queryKey: ["calendar"] });
    } catch (err) {
      rollback();
      revert();
      setActionError(
        err instanceof Error && err.message
          ? `Couldn’t move event: ${err.message}`
          : "Couldn’t move event.",
      );
    }
  }
}

function instanceForEvent(
  instances: EventInstanceWire[],
  event: EventApi,
): EventInstanceWire | null {
  const props = event.extendedProps as {
    eventId?: string;
    recurrenceKey?: string;
  };
  if (!props.eventId || !props.recurrenceKey) return null;
  for (const ins of instances) {
    if (
      ins.event_id === props.eventId &&
      ins.recurrence_key === props.recurrenceKey
    ) {
      return ins;
    }
  }
  return null;
}

function optimisticallyUpdateEventTime(
  qc: QueryClient,
  eventID: string,
  recurrenceKey: string,
  startsAt: string,
  endsAt: string,
  allDay: boolean,
): () => void {
  const snapshots = qc.getQueriesData<EventQueryOut>({
    queryKey: ["calendar", "events"],
  });
  qc.setQueriesData<EventQueryOut>(
    { queryKey: ["calendar", "events"] },
    (old) =>
      old && {
        ...old,
        list: old.list.map((ins) =>
          ins.event_id === eventID && ins.recurrence_key === recurrenceKey
            ? { ...ins, starts_at: startsAt, ends_at: endsAt, all_day: allDay }
            : ins,
        ),
      },
  );
  return () => {
    for (const [queryKey, data] of snapshots) {
      qc.setQueryData(queryKey as QueryKey, data);
    }
  };
}

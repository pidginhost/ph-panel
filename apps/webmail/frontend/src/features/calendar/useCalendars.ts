// Phase 4 SPA hook layer. Backs the calendar grid with TanStack Query
// against the existing `/api/rpc` envelope.

import { useQuery, useQueryClient } from "@tanstack/react-query";
import { call } from "@/lib/rpc";

export interface CalendarWire {
  id: string;
  slug: string;
  name: string;
  description: string;
  color: string;
  timezone: string;
  ctag: string;
  sync_token: number;
  created_at: string;
  updated_at: string;
}

interface CalendarGetOut {
  list: CalendarWire[];
  not_found: string[];
}

export function useCalendars() {
  return useQuery<CalendarWire[]>({
    queryKey: ["calendar", "list"],
    queryFn: async () => {
      const res = await call<CalendarGetOut>("Calendar/get", {});
      return res?.list ?? [];
    },
    staleTime: 5 * 60 * 1000,
  });
}

export interface EventInstanceWire {
  event_id: string;
  calendar_id: string;
  etag?: string;
  recurrence_key: string;
  starts_at: string;
  ends_at: string;
  original_starts_at?: string;
  all_day: boolean;
  summary: string;
  location?: string;
  rrule?: string;
  timezone?: string;
  is_exception: boolean;
}

export interface EventQueryOut {
  list: EventInstanceWire[];
  // Set when a limit left occurrences out of the list.
  incomplete?: boolean;
}

export function useEvents(params: {
  calendarIDs: string[];
  start: Date | null;
  end: Date | null;
}) {
  const enabled =
    !!params.start && !!params.end && params.calendarIDs.length > 0;
  return useQuery<EventQueryOut>({
    queryKey: [
      "calendar",
      "events",
      params.calendarIDs.slice().sort().join(","),
      params.start?.toISOString() ?? "",
      params.end?.toISOString() ?? "",
    ],
    queryFn: async () => {
      if (!params.start || !params.end) return { list: [] };
      return call<EventQueryOut>("Event/query", {
        calendar_ids: params.calendarIDs,
        start: params.start.toISOString(),
        end: params.end.toISOString(),
      });
    },
    enabled,
    staleTime: 30 * 1000,
  });
}

// useInvalidateCalendar wipes cached calendar/event queries so the
// next render re-fetches. Called after Calendar/set and Event/set
// mutations.
export function useInvalidateCalendar() {
  const qc = useQueryClient();
  return () => {
    qc.invalidateQueries({ queryKey: ["calendar"] });
  };
}

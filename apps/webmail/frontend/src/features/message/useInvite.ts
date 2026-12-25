// Calendar invitation (iMIP) hooks.
//
// useInvite fetches the parsed VEVENT REQUEST for an open message (the
// backend returns found:false for non-invite messages, so the card
// simply renders nothing). useRsvp sends the accept / decline /
// tentative response: the server emails a METHOD:REPLY to the organizer
// and writes the event into the user's calendar, or removes it on a decline.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { call } from "@/lib/rpc";
import type { CalendarInviteOut, CalendarRsvpOut } from "@/lib/types";

export type RsvpAction = "accepted" | "declined" | "tentative";

export function inviteQueryKey(emailId: string) {
  return ["invite", emailId] as const;
}

export function useInvite(emailId: string | undefined) {
  return useQuery<CalendarInviteOut>({
    queryKey: ["invite", emailId ?? ""],
    enabled: !!emailId,
    queryFn: () =>
      call<CalendarInviteOut>("Calendar/invite", { email_id: emailId }),
    staleTime: 5 * 60_000,
  });
}

export function useRsvp(emailId: string) {
  const qc = useQueryClient();
  return useMutation<CalendarRsvpOut, Error, RsvpAction>({
    mutationFn: (action) =>
      call<CalendarRsvpOut>("Calendar/rsvp", {
        email_id: emailId,
        part_stat: action,
      }),
    onSuccess: (result) => {
      qc.setQueryData<CalendarInviteOut>(inviteQueryKey(emailId), (old) =>
        old ? { ...old, your_part_stat: result.part_stat.toUpperCase() } : old,
      );
      // The answer adds, changes or removes the event; refetch the grid.
      void qc.invalidateQueries({ queryKey: ["calendar", "events"] });
    },
  });
}

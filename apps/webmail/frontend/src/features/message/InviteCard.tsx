// Calendar invitation card, rendered above an invite message's body.
//
// Shows the event summary, time, location, and organizer, plus Accept /
// Tentative / Decline actions. Choosing one sends the iMIP reply and
// reflects the resulting status. Non-invite messages render nothing.

import { useInvite, useRsvp, type RsvpAction } from "./useInvite";
import { CalendarIcon } from "@/components/icons";

function formatRange(startISO: string, endISO: string, allDay: boolean): string {
  if (!startISO) return "";
  const start = new Date(startISO);
  if (allDay) return start.toLocaleDateString();
  const startText = start.toLocaleString();
  if (!endISO) return startText;
  const end = new Date(endISO);
  const sameDay = start.toDateString() === end.toDateString();
  const endText = sameDay
    ? end.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })
    : end.toLocaleString();
  return `${startText} – ${endText}`;
}

function statusLabel(partStat: string): string | null {
  switch (partStat.toUpperCase()) {
    case "ACCEPTED":
      return "You accepted this invitation.";
    case "DECLINED":
      return "You declined this invitation.";
    case "TENTATIVE":
      return "You tentatively accepted this invitation.";
    default:
      return null;
  }
}

export function InviteCard({ emailId }: { emailId: string }) {
  const { data, isLoading } = useInvite(emailId);
  const rsvp = useRsvp(emailId);

  if (isLoading || !data?.found) return null;

  const currentStatus = statusLabel(rsvp.data?.part_stat ?? data.your_part_stat ?? "");

  const actions: { action: RsvpAction; label: string; tone: string }[] = [
    {
      action: "accepted",
      label: "Accept",
      tone: "bg-primary text-primary-foreground hover:bg-primary/90",
    },
    {
      action: "tentative",
      label: "Tentative",
      tone: "border border-border text-foreground hover:bg-muted",
    },
    {
      action: "declined",
      label: "Decline",
      tone: "border border-border text-destructive hover:bg-muted",
    },
  ];

  return (
    <section
      aria-label="Calendar invitation"
      className="mb-4 rounded-xl border border-border bg-muted/30 p-4"
    >
      <div className="flex items-start gap-3">
        <CalendarIcon className="mt-0.5 size-5 shrink-0 text-primary" />
        <div className="min-w-0 flex-1">
          <p className="text-sm font-semibold text-foreground">
            {data.summary || "(no title)"}
          </p>
          <p className="mt-0.5 text-xs text-muted-foreground">
            {formatRange(data.start ?? "", data.end ?? "", data.all_day)}
          </p>
          {data.location && (
            <p className="mt-0.5 text-xs text-muted-foreground">
              {data.location}
            </p>
          )}
          {data.organizer && (
            <p className="mt-0.5 text-xs text-muted-foreground">
              Organizer: {data.organizer_name || data.organizer}
            </p>
          )}
          {data.attendees.length > 0 && (
            <p className="mt-0.5 text-xs text-muted-foreground">
              {data.attendees.length}{" "}
              {data.attendees.length === 1 ? "guest" : "guests"}
            </p>
          )}
        </div>
      </div>

      {currentStatus && (
        <p className="mt-3 text-xs font-medium text-foreground">
          {currentStatus}
        </p>
      )}

      {rsvp.data?.calendar_unchanged && (
        <p role="status" className="mt-2 text-xs text-foreground">
          Your answer was sent, but your calendar was not changed. The
          invitation does not match the event there. Check who sent it.
        </p>
      )}

      <div className="mt-3 flex flex-wrap gap-2">
        {actions.map(({ action, label, tone }) => (
          <button
            key={action}
            type="button"
            disabled={rsvp.isPending}
            onClick={() => rsvp.mutate(action)}
            className={`rounded-md px-3 py-1.5 text-sm font-medium transition focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50 ${tone}`}
          >
            {label}
          </button>
        ))}
      </div>

      {rsvp.isError && (
        <p role="alert" className="mt-2 text-xs text-destructive">
          Could not send your response. Please try again.
        </p>
      )}
    </section>
  );
}

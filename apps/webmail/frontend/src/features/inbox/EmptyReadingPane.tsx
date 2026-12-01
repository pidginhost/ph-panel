// Empty reading-pane state.
//
// The reading pane (region 4 of the mail layout) is always present. When
// no thread is open this centered placeholder fills it: a large muted
// envelope mark, a title, a muted hint line, and a Compose action that
// routes to the composer — matching the reference mail client.

import { Link } from "react-router";
import { ComposeIcon, MailIcon } from "@/components/icons";

export function EmptyReadingPane() {
  return (
    <div className="flex h-full flex-col items-center justify-center gap-4 px-6 text-center">
      <span
        aria-hidden="true"
        className="flex size-20 items-center justify-center rounded-full bg-muted text-muted-foreground"
      >
        <MailIcon className="size-10" />
      </span>
      <div className="space-y-1">
        <h2 className="text-lg font-semibold text-foreground">
          No conversation selected
        </h2>
        <p className="max-w-xs text-sm text-muted-foreground">
          Choose a conversation from the list to read it here.
        </p>
      </div>
      <Link
        to="/compose"
        className="inline-flex items-center gap-2 rounded-lg bg-primary px-4 py-2 text-sm font-semibold text-primary-foreground shadow-sm transition hover:bg-primary/90 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2 focus-visible:ring-offset-background"
      >
        <ComposeIcon className="size-4" />
        Compose
      </Link>
    </div>
  );
}

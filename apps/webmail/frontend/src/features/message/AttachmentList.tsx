// Attachment list for a single message.
//
// Items are the Email/get "attachments" entries (the generated
// EmailAttachment type). Each row links to the item's download_url, the
// same-origin route that streams the part as a forced download; the
// session cookie authenticates it, so the link carries no token. The
// name is sender-controlled and is only ever rendered as text. We keep
// the file size in KB rounded to the nearest integer for the v1 UI;
// finer formatting (KB/MB/GB switch) can land later without changing the
// wire shape.

import type { EmailAttachment } from "@/lib/types";

interface Props {
  items: EmailAttachment[];
}

export function AttachmentList({ items }: Props) {
  if (!items.length) return null;
  return (
    <ul aria-label="Attachments" className="mt-3 flex flex-wrap gap-2 border-t border-border pt-3">
      {items.map((a) => (
        <li key={a.part_id}>
          <a
            href={a.download_url}
            download={a.name}
            className="flex items-center gap-2 rounded-lg border border-border bg-muted/50 px-3 py-1.5 text-sm transition hover:bg-muted"
          >
            <span aria-hidden="true" className="text-muted-foreground">
              📎
            </span>
            <span className="font-medium text-foreground">
              {a.name || "attachment"}
            </span>
            <span className="text-xs text-muted-foreground">
              {Math.round(a.size / 1024)} KB
            </span>
          </a>
        </li>
      ))}
    </ul>
  );
}

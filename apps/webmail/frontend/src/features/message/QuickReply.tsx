import { useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { call, RpcError } from "@/lib/rpc";
import { ReplyIcon, SendIcon, ExpandIcon, CloseIcon } from "@/components/icons";
import { Editor } from "@/features/compose/Editor";
import type { StartedReply } from "@/features/compose/replyDraft";
import { RecipientField } from "@/features/compose/RecipientField";
import {
  type EmailSendBody,
  SENT_COPY_NOTICE,
  sentCopyMissing,
} from "@/features/compose/sentCopy";
import type { MessageData } from "./MessageView";
import {
  buildReferences,
  firstAddress,
  headerValue,
  replySubject,
} from "./replyHeaders";

interface Identity {
  id: string;
  display_name: string;
  from_email: string;
  is_default: boolean;
}

interface IdentityGetBody {
  list?: Identity[];
}

interface Props {
  // The message the reply targets, normally the most recent message in
  // the open thread.
  message: MessageData;
  threadId: string;
  // Called after a successful send so the parent can refetch the thread.
  onSent?: () => void;
}

export function QuickReply({ message, threadId, onSent }: Props) {
  const nav = useNavigate();
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  const [bodyHtml, setBodyHtml] = useState("");
  const [bodyText, setBodyText] = useState("");
  const [cc, setCc] = useState<string[]>([]);
  const [bcc, setBcc] = useState<string[]>([]);
  const [showCc, setShowCc] = useState(false);
  const [sending, setSending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [copyMissing, setCopyMissing] = useState(false);
  const containerRef = useRef<HTMLDivElement | null>(null);

  const identityQuery = useQuery({
    queryKey: ["identities"],
    queryFn: async () => {
      const body = await call<IdentityGetBody>("Identity/get");
      return body?.list ?? [];
    },
    staleTime: 5 * 60_000,
    enabled: open,
  });

  const replyTo = firstAddress(message.reply_to) || firstAddress(message.from);
  const subject = replySubject(message.subject);
  const identities = identityQuery.data;
  const defaultIdentity =
    identities?.find((i) => i.is_default) ?? identities?.[0];

  // Reset the draft whenever the targeted thread changes so a stale reply
  // body never bleeds across messages.
  useEffect(() => {
    setOpen(false);
    setBodyHtml("");
    setBodyText("");
    setCc([]);
    setBcc([]);
    setShowCc(false);
    setError(null);
    setCopyMissing(false);
  }, [threadId]);

  function collapse() {
    setOpen(false);
    setBodyHtml("");
    setBodyText("");
    setCc([]);
    setBcc([]);
    setShowCc(false);
    setError(null);
  }

  async function send() {
    if (sending) return;
    if (!replyTo) {
      setError("This message has no reply address.");
      return;
    }
    if (!bodyText.trim() && !bodyHtml.replace(/<[^>]*>/g, "").trim()) {
      setError("Write a message before sending.");
      return;
    }
    setSending(true);
    setError(null);
    try {
      const identity = await identityForSend();
      if (!identity) {
        setError("Configure a sender identity before replying.");
        return;
      }
      const repliedToMessageID = headerValue(message.message_id);
      const result = await call<EmailSendBody>("Email/send", {
        identity_id: identity.id,
        to: [replyTo],
        cc,
        bcc,
        subject,
        body_html: bodyHtml,
        body_text: bodyText,
        in_reply_to: repliedToMessageID,
        references: buildReferences(message.references, repliedToMessageID),
        attachments: [],
        sign_smime: false,
        sign_openpgp: false,
        encrypt_openpgp: false,
      });
      collapse();
      setCopyMissing(sentCopyMissing(result));
      onSent?.();
    } catch (err) {
      setError(
        err instanceof RpcError
          ? err.detail
          : err instanceof Error
            ? err.message
            : "Could not send reply",
      );
    } finally {
      setSending(false);
    }
  }

  async function identityForSend(): Promise<Identity | undefined> {
    if (defaultIdentity) return defaultIdentity;
    const result = await identityQuery.refetch();
    if (result.error) {
      throw result.error;
    }
    const loaded = result.data ?? [];
    return loaded.find((i) => i.is_default) ?? loaded[0];
  }

  function openFullComposer() {
    const started: StartedReply = { bodyHtml, bodyText, cc, bcc };
    // History survives logout and reload. Keep the text and addresses
    // in the account's query cache and pass only a one-use lookup key.
    const replyKey = crypto.getRandomValues(new Uint32Array(4)).join("-");
    queryClient.setQueryData(["startedReply", replyKey], started);
    nav(`/compose?${new URLSearchParams({ reply: threadId })}`, {
      state: { replyKey },
    });
  }

  function onKeyDown(e: React.KeyboardEvent<HTMLDivElement>) {
    if ((e.metaKey || e.ctrlKey) && e.key === "Enter") {
      e.preventDefault();
      e.stopPropagation();
      void send();
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      collapse();
    }
  }

  if (!open) {
    return (
      <div className="border-t border-border bg-card/40 p-3">
        {copyMissing && (
          <p role="status" className="mb-2 text-xs text-foreground">
            {SENT_COPY_NOTICE}
          </p>
        )}
        <button
          type="button"
          onClick={() => {
            setCopyMissing(false);
            setOpen(true);
          }}
          className="flex w-full items-center gap-2 rounded-lg border border-border bg-background px-3 py-2 text-left text-sm text-muted-foreground transition hover:border-ring hover:text-foreground"
        >
          <ReplyIcon className="size-4" />
          Reply{replyTo ? ` to ${replyTo}` : ""}…
        </button>
      </div>
    );
  }

  return (
    <div
      ref={containerRef}
      onKeyDown={onKeyDown}
      className="flex flex-col gap-2 border-t border-border bg-card/40 p-3"
    >
      <div className="flex items-center justify-between gap-2 text-sm">
        <span className="min-w-0 truncate text-muted-foreground">
          Reply to{" "}
          <span className="font-medium text-foreground">
            {replyTo || "(no address)"}
          </span>
        </span>
        <div className="flex items-center gap-1">
          {!showCc && (
            <button
              type="button"
              onClick={() => setShowCc(true)}
              className="rounded-md px-2 py-1 text-xs font-medium text-muted-foreground transition hover:bg-muted hover:text-foreground"
            >
              Cc/Bcc
            </button>
          )}
          <button
            type="button"
            onClick={openFullComposer}
            aria-label="Open in composer"
            title="Open in composer"
            className="flex items-center gap-1 rounded-md px-2 py-1 text-xs font-medium text-muted-foreground transition hover:bg-muted hover:text-foreground"
          >
            <ExpandIcon className="size-3.5" />
            <span className="hidden sm:inline">Composer</span>
          </button>
          <button
            type="button"
            onClick={collapse}
            aria-label="Discard reply"
            title="Discard"
            className="flex items-center justify-center rounded-md p-1 text-muted-foreground transition hover:bg-muted hover:text-foreground"
          >
            <CloseIcon className="size-4" />
          </button>
        </div>
      </div>

      {showCc && (
        <div className="overflow-hidden rounded-lg border border-border">
          <RecipientField label="Cc" values={cc} onChange={setCc} />
          <RecipientField label="Bcc" values={bcc} onChange={setBcc} />
        </div>
      )}

      <div className="rounded-lg border border-border bg-card">
        <Editor
          autoFocus
          html={bodyHtml}
          onChange={(html, text) => {
            setBodyHtml(html);
            setBodyText(text);
          }}
        />
      </div>

      {error && (
        <p role="alert" className="text-xs text-destructive">
          {error}
        </p>
      )}

      <div className="flex items-center justify-between gap-2">
        <span className="text-xs text-muted-foreground">
          {defaultIdentity
            ? `From ${defaultIdentity.from_email}`
            : identityQuery.isFetching
              ? "Loading identity"
              : "No identity configured"}
          {" · "}
          <kbd className="rounded bg-muted px-1 py-0.5 text-[0.65rem]">
            {navigatorMeta()}+Enter
          </kbd>{" "}
          to send
        </span>
        <button
          type="button"
          onClick={() => void send()}
          disabled={sending}
          className="flex items-center gap-1.5 rounded-lg bg-primary px-4 py-1.5 text-sm font-medium text-primary-foreground shadow-sm transition hover:bg-primary/90 disabled:opacity-60"
        >
          <SendIcon className="size-4" />
          {sending ? "Sending…" : "Send"}
        </button>
      </div>
    </div>
  );
}

// navigatorMeta returns the platform's compose-modifier glyph for the
// keyboard hint (Command on Apple, Ctrl elsewhere).
function navigatorMeta(): string {
  if (typeof navigator === "undefined") return "Ctrl";
  return /Mac|iP(hone|ad|od)/.test(navigator.platform) ? "⌘" : "Ctrl";
}

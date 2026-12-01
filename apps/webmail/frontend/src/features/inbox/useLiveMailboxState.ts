// Phase 3 foreground live state.
//
// Mints an EventStreamToken via the JMAP RPC envelope, opens a native
// EventSource against /api/events?stream_token=..., and invalidates
// TanStack Query caches when the server emits mailbox_changed or
// resync events.
//
// The hook owns the stream lifecycle:
//   - mount: mint a token, open EventSource
//   - mailboxId change: close + remint + reopen
//   - unmount: close EventSource
//
// EventSource auto-reconnects on transport drops before the stream
// token expires so the browser can send Last-Event-ID for ring replay.
// Once the token expires (~120s), the hook closes the stream, mints a
// fresh token, and opens a new EventSource.

import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";

import { call } from "@/lib/rpc";

interface EventStreamTokenCreateOut {
  token: string;
  expires_at: string;
}

interface MailboxChangedPayload {
  mailbox_id: string;
  since?: string;
  exists?: number;
}

interface ResyncPayload {
  mailbox_id: string;
  reason: string;
}

export interface LiveMailboxState {
  /** True between EventSource.open and close. */
  connected: boolean;
  /** Last server-stamped reason for the most recent resync, if any. */
  lastResyncReason: string | null;
}

type TimeoutID = ReturnType<typeof setTimeout>;

const tokenMintRetryInitialMs = 1_000;
const tokenMintRetryMaxMs = 30_000;

/**
 * useLiveMailboxState opens an SSE stream for the given mailbox and
 * invalidates TanStack Query caches when the server reports a
 * delivery or asks the client to resync.
 *
 * Pass an empty string to keep the hook idle (e.g. before a mailbox
 * is selected).
 */
export function useLiveMailboxState(mailboxId: string): LiveMailboxState {
  const qc = useQueryClient();
  const [connected, setConnected] = useState(false);
  const [lastResyncReason, setLastResyncReason] = useState<string | null>(null);
  // Hold the active EventSource in a ref so the effect cleanup
  // closes the right instance even after a mailbox switch.
  const sourceRef = useRef<EventSource | null>(null);

  useEffect(() => {
    if (!mailboxId) {
      sourceRef.current?.close();
      sourceRef.current = null;
      setConnected(false);
      return;
    }

    let cancelled = false;
    let restartTimer: TimeoutID | null = null;
    let tokenMintRetryMs = tokenMintRetryInitialMs;

    const clearRestartTimer = () => {
      if (restartTimer) {
        clearTimeout(restartTimer);
        restartTimer = null;
      }
    };

    const closeSource = (source: EventSource | null = sourceRef.current) => {
      if (!source) return;
      source.close();
      if (sourceRef.current === source) {
        sourceRef.current = null;
        setConnected(false);
      }
    };

    const invalidateMailboxState = (targetMailboxId: string) => {
      qc.invalidateQueries({
        queryKey: ["threadList", targetMailboxId],
      });
      qc.invalidateQueries({ queryKey: ["mailboxes"] });
      qc.invalidateQueries({ queryKey: ["thread"] });
    };

    const openStream = async () => {
      clearRestartTimer();
      let out: EventStreamTokenCreateOut;
      try {
        out = await call<EventStreamTokenCreateOut>(
          "EventStreamToken/create",
          { mailbox_id: mailboxId },
        );
      } catch {
        if (cancelled) return;
        const delay = tokenMintRetryMs;
        tokenMintRetryMs = Math.min(
          tokenMintRetryMs * 2,
          tokenMintRetryMaxMs,
        );
        restartTimer = setTimeout(() => {
          void openStream();
        }, delay);
        return;
      }
      if (cancelled) return;
      tokenMintRetryMs = tokenMintRetryInitialMs;

      const expiresAtMs = Date.parse(out.expires_at);
      const url = `/api/events?stream_token=${encodeURIComponent(out.token)}`;
      const source = new EventSource(url, { withCredentials: true });
      sourceRef.current = source;

      source.addEventListener("open", () => {
        if (!cancelled && sourceRef.current === source) setConnected(true);
      });
      source.addEventListener("error", () => {
        if (cancelled || sourceRef.current !== source) return;
        setConnected(false);
        if (Number.isFinite(expiresAtMs) && Date.now() >= expiresAtMs) {
          closeSource(source);
          void openStream();
        }
      });

      source.addEventListener("hello", () => {
        // No invalidation; hello carries metadata only.
      });
      source.addEventListener("mailbox_changed", (ev) => {
        if (cancelled || sourceRef.current !== source) return;
        const data = parseMailboxChangedPayload(ev);
        if (!data) return;
        invalidateMailboxState(data.mailbox_id);
      });
      source.addEventListener("resync", (ev) => {
        if (cancelled || sourceRef.current !== source) return;
        const data = parseResyncPayload(ev);
        if (data?.reason) setLastResyncReason(data.reason);
        invalidateMailboxState(data?.mailbox_id ?? mailboxId);
      });

      if (Number.isFinite(expiresAtMs)) {
        restartTimer = setTimeout(() => {
          if (cancelled || sourceRef.current !== source) return;
          closeSource(source);
          void openStream();
        }, Math.max(0, expiresAtMs - Date.now()));
      }
    };

    void openStream();

    return () => {
      cancelled = true;
      clearRestartTimer();
      closeSource();
    };
  }, [mailboxId, qc]);

  return { connected, lastResyncReason };
}

function parseEvent<T>(ev: MessageEvent): T | null {
  try {
    return JSON.parse(ev.data) as T;
  } catch {
    return null;
  }
}

function parseMailboxChangedPayload(ev: MessageEvent): MailboxChangedPayload | null {
  const data = parseEvent<Partial<MailboxChangedPayload>>(ev);
  if (!isNonEmptyString(data?.mailbox_id)) return null;
  return {
    mailbox_id: data.mailbox_id,
    since: isNonEmptyString(data.since) ? data.since : undefined,
    exists: typeof data.exists === "number" ? data.exists : undefined,
  };
}

function parseResyncPayload(ev: MessageEvent): Partial<ResyncPayload> | null {
  const data = parseEvent<Partial<ResyncPayload>>(ev);
  if (!data) return null;
  return {
    mailbox_id: isNonEmptyString(data.mailbox_id) ? data.mailbox_id : undefined,
    reason: isNonEmptyString(data.reason) ? data.reason : undefined,
  };
}

function isNonEmptyString(value: unknown): value is string {
  return typeof value === "string" && value.length > 0;
}

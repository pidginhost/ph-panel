// Tests for the hash-first autosave loop.
//
// What we pin here:
//   - Debounce is 2s (D4 spec): nothing fires before the window
//     elapses; a burst of edits collapses into one save.
//   - Under agent locality, Draft/set is called with hashes + base64
//     MIME, never with attachment bytes inline.
//   - When Draft/set returns missing_attachment_hashes, the SPA PUTs
//     each missing blob via /dav-proxy/blob/<sha> and retries.
//   - flushNow() bypasses the debounce.
//   - A re-save with no edits and no missing hashes is a single
//     round trip (idempotency).
//
// Mocks: `@/lib/rpc` is intercepted so we capture every Draft/set
// payload; `@/lib/dav` is intercepted so locality is deterministic;
// `globalThis.fetch` is replaced so blob PUTs are observable.
//
// The save-flow tests use flushNow() instead of fake timers so the
// async chain (locality probe -> hash -> save -> apply) drains on
// real microtask order; the dedicated debounce tests still exercise
// the timer with fake-time advancement.

import { deferred } from "@/test/deferred";
import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { renderHook, act, waitFor } from "@testing-library/react";

const callMock = vi.fn();
const localityMock = vi.fn();
const blobBaseMock = vi.fn();

vi.mock("@/lib/rpc", async () => {
  const actual = await vi.importActual<typeof import("@/lib/rpc")>("@/lib/rpc");
  return {
    ...actual,
    call: (method: string, args: Record<string, unknown>) =>
      callMock(method, args),
  };
});

vi.mock("@/lib/dav", async () => {
  const actual = await vi.importActual<typeof import("@/lib/dav")>("@/lib/dav");
  return {
    ...actual,
    loadDAVLocality: () => localityMock(),
    attachmentBlobBase: () => blobBaseMock(),
  };
});

import { useCompose, type Attachment } from "./composeStore";
import { useDraftSync, AUTOSAVE_DEBOUNCE_MS } from "./useDraftSync";
import { hashBlob } from "./hashAttachment";

const draftId = "11111111-2222-3333-4444-555555555555";

const originalFetch = globalThis.fetch;

beforeEach(() => {
  document.cookie = "phpanel_webmail_csrf=tab; Path=/";
  callMock.mockReset();
  localityMock.mockReset();
  blobBaseMock.mockReset();
  useCompose.getState().reset();
  // Default to agent locality unless the test overrides.
  localityMock.mockResolvedValue("agent");
  blobBaseMock.mockResolvedValue("/dav-proxy/blob");
});

afterEach(() => {
  vi.useRealTimers();
  globalThis.fetch = originalFetch;
});

function primeDraft(): void {
  useCompose.setState({
    draftId,
    identityId: null,
    to: ["bob@example.org"],
    cc: [],
    bcc: [],
    subject: "Hello",
    bodyHtml: "",
    bodyText: "body",
    attachments: [],
    contentVersion: 1,
    revision: "1:1",
    dirty: false,
  });
}

describe("useDraftSync — debounce timing", () => {
  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
  });

  it("does not save before AUTOSAVE_DEBOUNCE_MS has elapsed", async () => {
    primeDraft();
    callMock.mockResolvedValue({ draft_id: draftId, revision: "1:2" });
    renderHook(() => useDraftSync());
    act(() => {
      useCompose.getState().setSubject("changed");
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(AUTOSAVE_DEBOUNCE_MS - 100);
    });
    expect(callMock).not.toHaveBeenCalled();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500);
    });
    await waitFor(() => expect(callMock).toHaveBeenCalledTimes(1));
    expect(callMock.mock.calls[0]?.[0]).toBe("Draft/set");
  });

  it("collapses a burst of edits into one save", async () => {
    primeDraft();
    callMock.mockResolvedValue({ draft_id: draftId, revision: "1:2" });
    renderHook(() => useDraftSync());
    act(() => {
      useCompose.getState().setSubject("a");
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500);
    });
    act(() => {
      useCompose.getState().setSubject("ab");
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(500);
    });
    act(() => {
      useCompose.getState().setSubject("abc");
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(AUTOSAVE_DEBOUNCE_MS + 200);
    });
    await waitFor(() => expect(callMock).toHaveBeenCalledTimes(1));
  });
});

describe("useDraftSync — hash-first agent locality save", () => {
  it("sends base64 MIME + hashes, never bytes inline", async () => {
    primeDraft();
    callMock.mockResolvedValue({ draft_id: draftId, revision: "1:2" });
    const bytes = new TextEncoder().encode("payload-bytes-canary");
    const file = new File([bytes], "doc.txt", { type: "text/plain" });
    const sha = await hashBlob(file);
    const attachment: Attachment = {
      blob_id: "",
      filename: "doc.txt",
      mime: "text/plain",
      size: file.size,
      sha256: sha,
      pendingBytes: file,
    };
    useCompose.getState().setAttachments([attachment]);

    const { result } = renderHook(() => useDraftSync());
    await act(async () => {
      await result.current.flushNow();
    });
    expect(callMock).toHaveBeenCalledTimes(1);
    const call0 = callMock.mock.calls[0] ?? [];
    const method = call0[0];
    const args = (call0[1] ?? {}) as Record<string, unknown>;
    expect(method).toBe("Draft/set");
    expect(args).toHaveProperty("attachment_hashes", [sha]);
    expect(args).toHaveProperty("if_match", "1:1");
    expect(args).toHaveProperty("draft_id", draftId);
    expect(typeof args.mime_body_base64).toBe("string");
    const mimeBase64 = args.mime_body_base64 as string;
    const mime = atob(mimeBase64);
    expect(mime).toContain(`X-PHPanel-Draft-ID: ${draftId}`);
    expect(mime).toContain(`X-PHPanel-Attachment-SHA256: ${sha}`);
    // Critical: attachment bytes must NOT appear in the MIME envelope.
    expect(mime).not.toContain("payload-bytes-canary");
    // The bytes also must not have been serialised into the RPC args.
    expect(JSON.stringify(args)).not.toContain("payload-bytes-canary");
  });

  it("uploads missing blobs via /dav-proxy/blob/<sha> then retries Draft/set", async () => {
    primeDraft();
    const bytes = new TextEncoder().encode("MUST-LAND-AT-AGENT");
    const file = new File([bytes], "doc.bin", {
      type: "application/octet-stream",
    });
    const sha = await hashBlob(file);
    useCompose.getState().setAttachments([
      {
        blob_id: "",
        filename: file.name,
        mime: file.type,
        size: file.size,
        sha256: sha,
        pendingBytes: file,
      },
    ]);

    // First Draft/set reports the hash is missing; second succeeds.
    callMock
      .mockResolvedValueOnce({
        draft_id: draftId,
        missing_attachment_hashes: [sha],
      })
      .mockResolvedValueOnce({
        draft_id: draftId,
        revision: "1:7",
      });

    const fetchSpy = vi.fn(
      async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        expect(url).toBe(`/dav-proxy/blob/${sha}`);
        expect(init?.method).toBe("PUT");
        expect(new Headers(init?.headers).get("X-CSRF-Token")).toBe("tab");
        const sent = init?.body;
        // The body must be a Blob (or File which is a Blob subclass),
        // not a JSON-serialised representation.
        expect(sent).toBeInstanceOf(Blob);
        return new Response(null, { status: 201 });
      },
    );
    globalThis.fetch = fetchSpy as typeof fetch;

    const { result } = renderHook(() => useDraftSync());
    await act(async () => {
      await result.current.flushNow();
    });

    expect(callMock).toHaveBeenCalledTimes(2);
    expect(fetchSpy).toHaveBeenCalledTimes(1);
    const s = useCompose.getState();
    expect(s.revision).toBe("1:7");
    expect(s.dirty).toBe(false);
    // The pending bytes drop off so a third save does not waste a
    // re-upload round trip when the agent already has the blob.
    expect(s.attachments[0]?.pendingBytes).toBeUndefined();
  });

  it("flushNow rejects when a required blob upload fails", async () => {
    primeDraft();
    const file = new File(["MISSING"], "doc.bin", {
      type: "application/octet-stream",
    });
    const sha = await hashBlob(file);
    useCompose.getState().setAttachments([
      {
        blob_id: "",
        filename: file.name,
        mime: file.type,
        size: file.size,
        sha256: sha,
        pendingBytes: file,
      },
    ]);
    callMock.mockResolvedValueOnce({
      draft_id: draftId,
      missing_attachment_hashes: [sha],
    });
    globalThis.fetch = vi.fn(
      async () => new Response(null, { status: 500 }),
    ) as typeof fetch;

    const { result } = renderHook(() => useDraftSync());
    await act(async () => {
      await expect(result.current.flushNow()).rejects.toThrow(/blob upload/);
    });

    expect(useCompose.getState().dirty).toBe(true);
    expect(callMock).toHaveBeenCalledTimes(1);
  });

  it("is a single round trip when no hashes are missing (idempotency)", async () => {
    primeDraft();
    callMock.mockResolvedValueOnce({ draft_id: draftId, revision: "1:5" });
    const fetchSpy = vi.fn(async () => new Response(null, { status: 200 }));
    globalThis.fetch = fetchSpy as typeof fetch;
    const { result } = renderHook(() => useDraftSync());
    act(() => {
      useCompose.getState().setSubject("change");
    });
    await act(async () => {
      await result.current.flushNow();
    });
    expect(callMock).toHaveBeenCalledTimes(1);
    expect(fetchSpy).not.toHaveBeenCalled();
    expect(useCompose.getState().revision).toBe("1:5");
    expect(useCompose.getState().dirty).toBe(false);
  });
});

describe("useDraftSync — flushNow()", () => {
  it("bypasses the debounce on Send / Discard", async () => {
    primeDraft();
    callMock.mockResolvedValue({ draft_id: draftId, revision: "1:9" });
    const { result } = renderHook(() => useDraftSync());
    act(() => {
      useCompose.getState().setSubject("flush me");
    });
    expect(callMock).not.toHaveBeenCalled();
    await act(async () => {
      await result.current.flushNow();
    });
    expect(callMock).toHaveBeenCalledTimes(1);
    expect(useCompose.getState().dirty).toBe(false);
  });

  it("does nothing when there is nothing dirty", async () => {
    primeDraft();
    callMock.mockResolvedValue({ draft_id: draftId, revision: "1:9" });
    const { result } = renderHook(() => useDraftSync());
    await act(async () => {
      await result.current.flushNow();
    });
    expect(callMock).not.toHaveBeenCalled();
  });

  it("clears the failure flag when the draft becomes clean", async () => {
    primeDraft();
    callMock.mockRejectedValueOnce(new Error("save failed"));
    const { result } = renderHook(() => useDraftSync());
    act(() => {
      useCompose.getState().setSubject("dirty");
    });

    await act(async () => {
      await expect(result.current.flushNow()).rejects.toThrow("save failed");
    });
    expect(result.current.saveFailed).toBe(true);

    act(() => {
      useCompose.getState().reset();
    });

    await waitFor(() => expect(result.current.saveFailed).toBe(false));
  });
});

describe("useDraftSync — panel locality fallback", () => {
  it("uses the JMAP update shape (no MIME body) when locality is panel", async () => {
    localityMock.mockResolvedValue("panel");
    primeDraft();
    callMock.mockResolvedValue({
      updated: { [draftId]: { content_version: 2 } },
    });
    const { result } = renderHook(() => useDraftSync());
    act(() => {
      useCompose.getState().setSubject("panel mode");
    });
    await act(async () => {
      await result.current.flushNow();
    });
    expect(callMock).toHaveBeenCalledTimes(1);
    const call0 = callMock.mock.calls[0] ?? [];
    const method = call0[0];
    const args = (call0[1] ?? {}) as Record<string, unknown>;
    expect(method).toBe("Draft/set");
    expect(args).toHaveProperty("update");
    expect(args).not.toHaveProperty("mime_body_base64");
    expect(args).not.toHaveProperty("attachment_hashes");
  });
});

describe("useDraftSync — changes during a save", () => {
  function pending(name: string): Attachment {
    return {
      blob_id: "",
      filename: name,
      mime: "text/plain",
      size: name.length,
      pendingBytes: new Blob([name]),
    };
  }

  // startSave runs flushNow up to its first Draft/set, which waits.
  async function startSave(reply: Record<string, unknown>) {
    const { promise: gate, resolve: release } = deferred<void>();
    callMock.mockImplementationOnce(async () => {
      await gate;
      return reply;
    });
    const { result, unmount } = renderHook(() => useDraftSync());
    act(() => useCompose.getState().setBody("<p>one</p>", "one"));
    let saving: Promise<void> = Promise.resolve();
    act(() => {
      saving = result.current.flushNow();
    });
    await waitFor(() => expect(callMock).toHaveBeenCalledTimes(1));
    return {
      unmount,
      finish: () =>
        act(async () => {
          release();
          await saving;
        }),
    };
  }

  it.each([
    ["agent", { draft_id: draftId, revision: "1:2" }],
    ["panel", { updated: { [draftId]: { content_version: 2 } } }],
  ])("keeps the draft dirty under %s locality", async (locality, reply) => {
    localityMock.mockResolvedValue(locality);
    primeDraft();
    const { finish, unmount } = await startSave(reply);
    act(() => {
      useCompose.getState().setBody("<p>one two</p>", "one two");
      useCompose.getState().setAttachments([pending("late")]);
    });
    await finish();
    const s = useCompose.getState();
    expect(s.dirty).toBe(true);
    expect(s.attachments[0]?.pendingBytes).toBeInstanceOf(Blob);
    expect([s.revision, s.contentVersion]).toEqual(
      locality === "agent" ? ["1:2", 1] : ["1:1", 2],
    );
    unmount();
  });

  it("does not touch another draft opened meanwhile", async () => {
    primeDraft();
    const { finish, unmount } = await startSave({
      draft_id: draftId,
      revision: "1:2",
    });
    act(() =>
      useCompose.setState({ draftId: "other", revision: "9:9", dirty: true }),
    );
    await finish();
    expect(useCompose.getState()).toMatchObject({
      draftId: "other",
      revision: "9:9",
      dirty: true,
    });
    unmount();
  });

  it("does not save another draft's content under the old id", async () => {
    primeDraft();
    const { promise: gate, resolve: release } = deferred<void>();
    localityMock.mockImplementation(async () => {
      await gate;
      return "agent";
    });
    const { result, unmount } = renderHook(() => useDraftSync());
    act(() => useCompose.getState().setSubject("mine"));
    const saving = result.current.flushNow();
    act(() => useCompose.getState().reset());
    await act(async () => {
      release();
      await saving;
    });
    expect(callMock).not.toHaveBeenCalled();
    unmount();
  });

  it("keeps an attachment added while another one is hashed", async () => {
    primeDraft();
    const { promise: gate, resolve: release } = deferred<void>();
    const first = pending("first");
    const bytes = first.pendingBytes!;
    const read = bytes.arrayBuffer.bind(bytes);
    bytes.arrayBuffer = async () => {
      await gate;
      return read();
    };
    callMock.mockResolvedValue({ draft_id: draftId, revision: "1:2" });
    const { result, unmount } = renderHook(() => useDraftSync());
    act(() => useCompose.getState().setAttachments([first]));
    const saving = result.current.flushNow();
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    act(() =>
      useCompose
        .getState()
        .setAttachments([
          ...useCompose.getState().attachments,
          pending("second"),
        ]),
    );
    await act(async () => {
      release();
      await saving;
    });
    expect(useCompose.getState().attachments.map((a) => a.filename)).toEqual([
      "first",
      "second",
    ]);
    const args = callMock.mock.calls[0]?.[1] as { attachment_hashes: string[] };
    expect(args.attachment_hashes).toHaveLength(2);
    unmount();
  });
});

it("does not upload or retry an old draft after an account reset", async () => {
  primeDraft();
  const sha = "a".repeat(64);
  useCompose.getState().setAttachments([{
    blob_id: "", filename: "note", mime: "text/plain", size: 1,
    pendingBytes: new Blob(["a"]), sha256: sha,
  }]);
  callMock.mockImplementationOnce(async () => {
    useCompose.getState().reset();
    return { missing_attachment_hashes: [sha] };
  }).mockResolvedValue({ revision: "1:3" });
  globalThis.fetch = vi.fn(async () => new Response(null));
  const { result } = renderHook(() => useDraftSync());
  await act(async () => result.current.flushNow());
  expect(fetch).not.toHaveBeenCalled();
  expect(callMock).toHaveBeenCalledTimes(1);
});

it("serializes flushes across a composer remount", async () => {
  primeDraft();
  const first = deferred<void>();
  callMock.mockImplementationOnce(async () => {
    await first.promise;
    return { revision: "1:2" };
  }).mockResolvedValue({ revision: "1:3" });
  useCompose.getState().setSubject("one");
  const old = renderHook(() => useDraftSync());
  const saving = old.result.current.flushNow();
  await waitFor(() => expect(callMock).toHaveBeenCalledTimes(1));
  old.unmount();
  useCompose.getState().setSubject("two");
  const next = renderHook(() => useDraftSync());
  await act(async () => {
    const second = next.result.current.flushNow();
    await new Promise((resolve) => setTimeout(resolve, 0));
    first.resolve();
    await Promise.all([saving, second]);
  });
  expect(callMock.mock.calls[1]?.[1]).toMatchObject({ if_match: "1:2" });
  expect(useCompose.getState()).toMatchObject({ dirty: false, revision: "1:3" });
});

it("keeps a panel draft dirty when the server omits the update result", async () => {
  primeDraft();
  localityMock.mockResolvedValue("panel");
  callMock.mockResolvedValue({});
  useCompose.getState().setSubject("unsaved");
  const { result } = renderHook(() => useDraftSync());
  await act(async () => {
    await expect(result.current.flushNow()).rejects.toThrow(/version/i);
  });
  expect(useCompose.getState().dirty).toBe(true);
});

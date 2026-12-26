// Compose feature smoke test.
//
// Renders the full Compose screen under a MemoryRouter so the in-component
// `useNavigate`, `useParams`, and `useSearchParams` hooks resolve against a
// router context. `@/lib/rpc` is mocked at module-eval time so no real
// fetch is ever issued: the mock returns a freshly-created draft for
// `Draft/set` and an empty identity list for `Identity/get`.
//
// The smoke assertion proves three things at once:
//   1. The component mounts without throwing (TipTap, Zustand, TanStack
//      Query all wire up).
//   2. The Subject input renders, so the form structure is present.
//   3. Clicking Cancel navigates to `/inbox`, which proves the router
//      integration works end-to-end.
//
// React Router ships `MemoryRouter`, `Routes`, and `Route` from the
// `react-router` package; there is no `react-router-dom` peer.

import { deferred } from "@/test/deferred";
import { afterEach, describe, it, expect, vi, beforeEach } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Routes, Route, useLocation } from "react-router";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";

const localityMock = vi.fn(async () => "panel");

const defaultCall = async (
  method: string,
  args?: Record<string, unknown>,
): Promise<Record<string, unknown>> => {
  if (method === "Draft/set" && args?.update) {
    const id = Object.keys(args.update)[0]!;
    return { updated: { [id]: { content_version: 2 } } };
  }
  if (method === "Draft/set") {
    return { created: { tmp: { id: "draft-1", content_version: 1 } } };
  }
  if (method === "Identity/get") {
    return { list: [] };
  }
  return {};
};

const callMock = vi.fn(defaultCall);
const rpcMock = vi.fn();

vi.mock("@/lib/rpc", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/rpc")>()),
  call: (method: string, args?: Record<string, unknown>) =>
    callMock(method, args),
  rpc: (...args: unknown[]) => rpcMock(...args),
  ref: (name: string, ...path: string[]) =>
    `#${name}${path.length > 0 ? "/" + path.join("/") : ""}`,
  RpcError: class RpcError extends Error {
    public readonly method: string;
    public readonly detail: string;
    constructor(method: string, detail: string) {
      super(`${method}: ${detail}`);
      this.name = "RpcError";
      this.method = method;
      this.detail = detail;
    }
  },
}));

vi.mock("@/lib/dav", () => ({
  loadDAVLocality: () => localityMock(),
}));

// openpgp + hash-wasm depend on WebStream / WASM features that jsdom
// does not implement. Compose imports `@/lib/openpgpCrypto` eagerly
// so the test surface needs to neutralise both modules.
vi.mock("openpgp", () => ({}));
vi.mock("hash-wasm", () => ({ argon2id: vi.fn() }));
vi.mock("@/lib/openpgpCrypto", () => ({
  encryptArmored: vi.fn(),
  signCleartext: vi.fn(),
  unwrapBundle: vi.fn(),
  b64urlDecode: vi.fn(),
  b64urlEncode: vi.fn(() => ""),
  newKdfParams: vi.fn(() => ({
    salt_b64url: "",
    memory_kib: 65536,
    iterations: 3,
    parallelism: 1,
    version: 19,
  })),
}));

// Import the component AFTER vi.mock so the mock binding is what Compose's
// `@/lib/rpc` import resolves to at module-evaluation time.
import Compose from "./Compose";
import { useCompose } from "./composeStore";
import { buildDraftMimeString } from "./draftMime";
import { RpcError } from "@/lib/rpc";
import * as hashing from "./hashAttachment";
import * as openpgpCrypto from "@/lib/openpgpCrypto";

function InboxStub() {
  const { state } = useLocation();
  return <div>{["Inbox here", state && JSON.stringify(state)].filter(Boolean).join(" ")}</div>;
}

function renderCompose(
  initialEntry: string | { pathname: string; search: string; state: unknown } =
    "/compose",
  routePath = "/compose",
  started?: unknown,
) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  if (started) client.setQueryData(["startedReply", "key"], started);
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <Routes>
          <Route path={routePath} element={<Compose />} />
          <Route path="/inbox" element={<InboxStub />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("Compose", () => {
  beforeEach(() => {
    callMock.mockReset();
    callMock.mockImplementation(defaultCall);
    localityMock.mockReset();
    localityMock.mockResolvedValue("panel");
    vi.mocked(openpgpCrypto.encryptArmored).mockReset();
    vi.mocked(openpgpCrypto.signCleartext).mockReset();
    vi.mocked(openpgpCrypto.unwrapBundle).mockReset();
    useCompose.getState().reset();
  });

  it("renders the composer and navigates to inbox on cancel", async () => {
    renderCompose();
    expect(await screen.findByPlaceholderText(/subject/i)).toBeInTheDocument();
    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: /cancel/i }));
    expect(await screen.findByText("Inbox here")).toBeInTheDocument();
  });

  it("binds uploads to the tab and ignores completion after reset", async () => {
    document.cookie = "phpanel_webmail_csrf=tab; Path=/";
    const upload = deferred<Response>();
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockReturnValue(upload.promise);
    try {
      renderCompose();
      await waitFor(() => expect(useCompose.getState().draftId).toBe("draft-1"));
      await userEvent.upload(screen.getByLabelText("Attach files"), new File(["a"], "note"));
      await waitFor(() => expect(fetchSpy).toHaveBeenCalled());
      const headers = new Headers(fetchSpy.mock.calls[0]?.[1]?.headers);
      expect(headers.get("X-CSRF-Token")).toBe("tab");
      await act(async () => {
        useCompose.getState().reset();
        upload.resolve(Response.json({ blob_id: "a", filename: "note", mime: "text/plain", size: 1 }));
      });
      expect(useCompose.getState().attachments).toEqual([]);
    } finally {
      fetchSpy.mockRestore();
    }
  });

  it("sends request_receipt when the read-receipt toggle is on", async () => {
    renderCompose();
    expect(await screen.findByPlaceholderText(/subject/i)).toBeInTheDocument();
    useCompose.setState({
      to: ["alice@example.com"],
      bodyText: "did you read this?",
      draftId: "draft-1",
    });
    const user = userEvent.setup();
    await user.click(screen.getByRole("checkbox", { name: /read receipt/i }));
    await user.click(screen.getByRole("button", { name: /send/i }));

    const sendCall = callMock.mock.calls.find(
      ([method]) => method === "Email/send",
    );
    expect(sendCall?.[1]).toMatchObject({ request_receipt: true });
  });

  it("omits request_receipt by default", async () => {
    renderCompose();
    expect(await screen.findByPlaceholderText(/subject/i)).toBeInTheDocument();
    useCompose.setState({
      to: ["alice@example.com"],
      bodyText: "hi",
      draftId: "draft-1",
    });
    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: /send/i }));

    const sendCall = callMock.mock.calls.find(
      ([method]) => method === "Email/send",
    );
    expect(sendCall?.[1]).toMatchObject({ request_receipt: false });
  });

  it("hides S/MIME signing when the selected identity has no active certificate", async () => {
    useCompose.setState({
      identityId: "11111111-1111-4111-8111-111111111111",
      signSmime: true,
    });
    renderCompose();
    expect(await screen.findByPlaceholderText(/subject/i)).toBeInTheDocument();

    expect(
      screen.queryByRole("checkbox", { name: /sign \(s\/mime\)/i }),
    ).not.toBeInTheDocument();
    await waitFor(() => {
      expect(useCompose.getState().signSmime).toBe(false);
    });
  });

  it("shows S/MIME signing when the selected identity has an active certificate", async () => {
    const identityID = "11111111-1111-4111-8111-111111111111";
    callMock.mockImplementation(async (method: string) => {
      if (method === "Draft/set") {
        return { created: { tmp: { id: "draft-1", content_version: 1 } } };
      }
      if (method === "Identity/get") {
        return {
          list: [
            {
              id: identityID,
              display_name: "Alice",
              from_email: "alice@example.com",
              is_default: true,
            },
          ],
        };
      }
      if (method === "Smime/cert/list") {
        return {
          certs: [
            {
              id: "22222222-2222-4222-8222-222222222222",
              identity_id: identityID,
              subject_dn: "CN=Alice",
              issuer_dn: "CN=Issuer",
              not_before: "2000-01-01T00:00:00Z",
              not_after: "2999-01-01T00:00:00Z",
              fingerprint_sha256_hex: "ab",
              created_at: "2026-06-01T00:00:00Z",
            },
          ],
        };
      }
      return {};
    });

    renderCompose();

    expect(
      await screen.findByRole("checkbox", { name: /sign \(s\/mime\)/i }),
    ).toBeInTheDocument();
  });

  it("mints a local draft id instead of calling panel create under agent locality", async () => {
    localityMock.mockResolvedValue("agent");
    const randomUUID = vi
      .spyOn(crypto, "randomUUID")
      .mockReturnValue("11111111-2222-4333-8444-555555555555");
    try {
      renderCompose();
      expect(
        await screen.findByPlaceholderText(/subject/i),
      ).toBeInTheDocument();
      expect(useCompose.getState().draftId).toBe(
        "11111111-2222-4333-8444-555555555555",
      );
      expect(
        callMock.mock.calls.some(
          ([method, args]) =>
            method === "Draft/set" &&
            typeof args === "object" &&
            args !== null &&
            "create" in args,
        ),
      ).toBe(false);
    } finally {
      randomUUID.mockRestore();
    }
  });

  it("hydrates an agent-locality draft with the agent Draft/get shape", async () => {
    localityMock.mockResolvedValue("agent");
    const draftID = "11111111-2222-3333-4444-555555555555";
    const sha = "a".repeat(64);
    const mime = buildDraftMimeString({
      draftId: draftID,
      identityEmail: null,
      to: ["to@example.org"],
      cc: [],
      bcc: [],
      subject: "Saved agent draft",
      bodyText: "body",
      bodyHtml: "",
      attachmentHashes: [sha],
      attachmentMeta: new Map([
        [sha, { filename: "saved.txt", mime: "text/plain", size: 4 }],
      ]),
      now: new Date("2026-05-26T10:00:00Z"),
    });
    callMock.mockImplementation(async (method: string) => {
      if (method === "Draft/get") {
        return {
          draft_id: draftID,
          revision: "9:2",
          mime_body_base64: btoa(mime),
          attachment_hashes: [sha],
        };
      }
      if (method === "Identity/get") return { list: [] };
      return {};
    });

    renderCompose(`/compose/${draftID}`, "/compose/:draftId");
    expect(
      await screen.findByDisplayValue("Saved agent draft"),
    ).toBeInTheDocument();
    const state = useCompose.getState();
    expect(callMock).toHaveBeenCalledWith("Draft/get", { draft_id: draftID });
    expect(state.revision).toBe("9:2");
    await waitFor(() =>
      expect(document.querySelector(".ProseMirror")).toHaveTextContent("body"),
    );
    expect(state.dirty).toBe(false);
    expect(state.attachments).toEqual([
      {
        blob_id: "",
        filename: "saved.txt",
        mime: "text/plain",
        size: 4,
        sha256: sha,
      },
    ]);
  });

  it("sends encrypt-only as plaintext for server-side PGP/MIME and surfaces a missing-key refusal", async () => {
    // Encrypt-only no longer encrypts in the browser: the body is posted
    // in the clear and the server encrypts the whole entity. The browser
    // must not prompt for a passphrase (no private key is used) and must
    // surface the server's missing-recipient-key refusal.
    callMock.mockImplementation(async (method: string, body?: unknown) => {
      if (method === "Draft/set") {
        return { created: { tmp: { id: "draft-1", content_version: 1 } } };
      }
      if (method === "Identity/get") return { list: [] };
      if (method === "Email/send") {
        const sent = body as { encrypt_openpgp?: boolean; body_text?: string };
        if (sent.encrypt_openpgp !== true || sent.body_text !== "secret") {
          throw new Error(`unexpected Email/send payload: ${JSON.stringify(sent)}`);
        }
        throw new RpcError("Email/send", "openpgp_no_recipient_key");
      }
      return {};
    });
    const promptSpy = vi.spyOn(window, "prompt");
    try {
      renderCompose();
      expect(
        await screen.findByPlaceholderText(/subject/i),
      ).toBeInTheDocument();
      useCompose.setState({
        to: ["Alice <alice@example.com>", "bob@example.com"],
        bodyText: "secret",
        encryptOpenpgp: true,
      });

      const user = userEvent.setup();
      await user.click(screen.getByRole("button", { name: /send/i }));

      expect(
        await screen.findByText(
          "No trusted OpenPGP key for one of the recipients.",
        ),
      ).toBeInTheDocument();
      expect(promptSpy).not.toHaveBeenCalled();
      // The browser does send (server-side path), unlike the old inline
      // path that refused before posting.
      expect(
        callMock.mock.calls.some(([method]) => method === "Email/send"),
      ).toBe(true);
      // No in-browser encryption happened for encrypt-only.
      expect(openpgpCrypto.encryptArmored).not.toHaveBeenCalled();
    } finally {
      promptSpy.mockRestore();
    }
  });

  it("signs and encrypts in one OpenPGP message without storing the passphrase", async () => {
    vi.mocked(openpgpCrypto.unwrapBundle).mockResolvedValue("UNLOCKED");
    vi.mocked(openpgpCrypto.encryptArmored).mockResolvedValue(
      "-----BEGIN PGP MESSAGE-----\n...",
    );
    const promptSpy = vi.spyOn(window, "prompt").mockReturnValue("secret");
    callMock.mockImplementation(async (method: string) => {
      if (method === "Draft/set") {
        return { created: { tmp: { id: "draft-1", content_version: 1 } } };
      }
      if (method === "Identity/get") return { list: [] };
      if (method === "Openpgp/ring/list") {
        return {
          entries: [
            {
              recipient_email: "alice@example.com",
              pubkey_armored: "PUB",
              trust_state: "trusted",
            },
          ],
        };
      }
      if (method === "Openpgp/key/list") {
        return {
          keys: [
            {
              private_key_ciphertext: "cipher",
              private_key_nonce: "nonce",
              kdf_params: {
                salt_b64url: "salt",
                memory_kib: 65536,
                iterations: 3,
                parallelism: 1,
                version: 19,
              },
            },
          ],
        };
      }
      return {};
    });
    try {
      renderCompose();
      expect(
        await screen.findByPlaceholderText(/subject/i),
      ).toBeInTheDocument();
      useCompose.setState({
        to: ["Alice <alice@example.com>"],
        bodyText: "secret body",
        signOpenpgp: true,
        encryptOpenpgp: true,
      });

      const user = userEvent.setup();
      await user.click(screen.getByRole("button", { name: /send/i }));

      await screen.findByText("Inbox here");
      expect(openpgpCrypto.unwrapBundle).toHaveBeenCalledWith(
        "cipher",
        "nonce",
        expect.any(Object),
        "secret",
      );
      expect(openpgpCrypto.signCleartext).not.toHaveBeenCalled();
      expect(openpgpCrypto.encryptArmored).toHaveBeenCalledWith(
        "secret body",
        ["PUB"],
        "UNLOCKED",
      );
      const sendCall = callMock.mock.calls.find(
        ([method]) => method === "Email/send",
      );
      expect(sendCall?.[1]).toMatchObject({
        body_html: "",
        body_text: "-----BEGIN PGP MESSAGE-----\n...",
        sign_openpgp: true,
        encrypt_openpgp: true,
      });
      expect(JSON.stringify(useCompose.getState())).not.toContain("secret");
    } finally {
      promptSpy.mockRestore();
    }
  });

  it("renders readable messages for send crypto refusal details", async () => {
    callMock.mockImplementation(async (method: string) => {
      if (method === "Draft/set") {
        return { created: { tmp: { id: "draft-1", content_version: 1 } } };
      }
      if (method === "Identity/get") return { list: [] };
      if (method === "Smime/cert/list") return { certs: [] };
      if (method === "Email/send") {
        throw new RpcError(
          "Email/send",
          "openpgp_encrypt_attachments_unsupported",
        );
      }
      return {};
    });

    renderCompose();
    expect(await screen.findByPlaceholderText(/subject/i)).toBeInTheDocument();
    useCompose.setState({
      identityId: "11111111-1111-4111-8111-111111111111",
      to: ["alice@example.com"],
      bodyText: "secret",
      draftId: "draft-1",
    });

    const user = userEvent.setup();
    await user.click(screen.getByRole("button", { name: /send/i }));

    expect(
      await screen.findByText(
        "Signed-and-encrypted OpenPGP messages cannot include attachments.",
      ),
    ).toBeInTheDocument();
  });
});

describe("Compose reply and forward", () => {
  const original = {
    id: "m:mbox-inbox:1:1",
    from: "Jane <jane@example.org>",
    to: "me@example.net, bob@example.org",
    cc: "eve@example.org",
    subject: "Plan",
    message_id: "m1@example.org",
    references: ["m0@example.org"],
    date: "2026-01-02T03:04:05Z",
    body_html: '<p>original</p><img src="https://track.example/p.gif">',
    body_text: "original",
    attachments: [] as unknown[],
  };
  const sent = () =>
    callMock.mock.calls.find(([m]) => m === "Email/send")?.[1] ?? {};
  const surface = () => document.querySelector(".ProseMirror");

  beforeEach(() => {
    callMock.mockReset();
    callMock.mockImplementation(async (method, args) =>
      method === "Identity/get"
        ? {
            list: [
              { id: "id-1", from_email: "me@example.net", is_default: true },
            ],
          }
        : defaultCall(method, args),
    );
    rpcMock.mockReset();
    rpcMock.mockResolvedValue([
      ["Email/get", { list: [{ subject: "older" }, original] }, "1"],
    ]);
    localityMock.mockReset();
    localityMock.mockResolvedValue("panel");
    useCompose.getState().reset();
  });

  it("opens a reply to the last message and sends its references", async () => {
    renderCompose("/compose?reply=t1");
    expect(await screen.findByDisplayValue("Re: Plan")).toBeInTheDocument();
    expect(screen.getByText("jane@example.org")).toBeInTheDocument();
    expect(screen.queryByText("bob@example.org")).not.toBeInTheDocument();
    await waitFor(() =>
      expect(surface()?.querySelector("blockquote")).toHaveTextContent(
        "original",
      ),
    );
    expect(surface()?.querySelector("img[src]")).toBeNull();
    await waitFor(() => expect(useCompose.getState().draftId).toBe("draft-1"));
    await userEvent.click(screen.getByRole("button", { name: /send/i }));
    await waitFor(() =>
      expect(sent()).toMatchObject({
        to: ["jane@example.org"],
        in_reply_to: "m1@example.org",
        references: ["m0@example.org", "m1@example.org"],
      }),
    );
    expect(await screen.findByText("Inbox here")).toBeInTheDocument();
    expect(useCompose.getState().inReplyTo).toBe("");
  });

  it("adds the other recipients to a reply to all", async () => {
    renderCompose("/compose?reply=t1&all=1");
    expect(await screen.findByText("bob@example.org")).toBeInTheDocument();
    expect(screen.getByText("eve@example.org")).toBeInTheDocument();
    expect(useCompose.getState().to).not.toContain("me@example.net");
  });

  it("keeps the text started in the quick reply", async () => {
    renderCompose({
      pathname: "/compose",
      search: "?reply=t1",
      state: { replyKey: "key" },
    }, "/compose", {
        bodyHtml: "<p>my answer</p>",
        bodyText: "my answer",
        cc: ["carol@example.org"],
        bcc: ["dan@example.org"],
    });
    await screen.findByDisplayValue("Re: Plan");
    await waitFor(() => expect(surface()).toHaveTextContent(/original/));
    expect(surface()?.textContent).toMatch(/^my answer.*original/);
    expect(useCompose.getState()).toMatchObject({
      cc: ["carol@example.org"],
      bcc: ["dan@example.org"],
    });
  });

  describe("forwarding attachments", () => {
    const attachment = (part: string, name: string) => ({
      part_id: part,
      name,
      type: "application/pdf",
      size: 3,
      download_url: `/api/attachment/mbox-a/1/2/${part}`,
    });
    // Serves the original files and stores the uploads.
    const serveFiles = (gate: Promise<unknown> = Promise.resolve()) => {
      const uploads: File[] = [];
      vi.stubGlobal(
        "fetch",
        vi.fn(async (url: string, init?: RequestInit) => {
          if (url.startsWith("/api/attachment/")) {
            await gate;
            return url.endsWith("/9")
              ? new Response("gone", { status: 404 })
              : new Response(`file ${url.at(-1)}`);
          }
          if (url !== "/api/upload") return new Response("{}");
          const file = (init?.body as FormData).get("file") as File;
          uploads.push(file);
          return new Response(
            JSON.stringify({
              blob_id: `blob-${uploads.length}`,
              filename: file.name,
              mime: file.type,
              size: file.size,
              sha256: "",
            }),
            { status: 201 },
          );
        }),
      );
      return uploads;
    };
    const forward = (...attachments: unknown[]) => {
      document.cookie = "phpanel_webmail_csrf=tab; Path=/";
      rpcMock.mockResolvedValue([
        ["Email/get", { list: [{ ...original, attachments }] }, "1"],
      ]);
      return renderCompose("/compose?forward=t1");
    };
    afterEach(() => vi.unstubAllGlobals());

    it("sends the original files, and only after all are attached", async () => {
      const gate = deferred<void>();
      const uploads = serveFiles(gate.promise);
      forward(attachment("2", "a.pdf"), attachment("3", ""));
      expect(await screen.findByDisplayValue("Fwd: Plan")).toBeInTheDocument();
      expect(useCompose.getState()).toMatchObject({ to: [], inReplyTo: "" });
      expect(screen.getByRole("button", { name: /^send$/i })).toBeDisabled();
      expect(screen.getByText(/adding the attachments/i)).toBeInTheDocument();

      gate.resolve();
      await waitFor(() =>
        expect(screen.getByRole("button", { name: /^send$/i })).toBeEnabled(),
      );
      expect(screen.queryByText(/adding the attachments/i)).toBeNull();
      expect(uploads.map((f) => [f.name, f.type])).toEqual([
        ["a.pdf", "application/pdf"],
        ["attachment", "application/pdf"],
      ]);
      await userEvent.click(screen.getByRole("button", { name: /^send$/i }));
      await waitFor(() =>
        expect(sent()).toMatchObject({
          attachments: [
            { blob_id: "blob-1", filename: "a.pdf" },
            { blob_id: "blob-2", filename: "attachment" },
          ],
        }),
      );
    });

    it("names the files it could not attach and keeps the others", async () => {
      serveFiles();
      forward(attachment("9", "lost.pdf"), attachment("3", "kept.pdf"));
      expect(await screen.findByRole("alert")).toHaveTextContent(/lost\.pdf/);
      expect(screen.getByRole("alert")).not.toHaveTextContent(/kept\.pdf/);
      expect(useCompose.getState().attachments.map((a) => a.filename)).toEqual(["kept.pdf"]);
      expect(screen.getByRole("button", { name: /^send$/i })).toBeEnabled();
    });

    it("ignores an upload that finishes after leaving the composer", async () => {
      const upload = deferred<Response>();
      const fetch = vi.fn(async (url: string) =>
        url === "/api/upload" ? upload.promise : new Response("original"),
      );
      vi.stubGlobal("fetch", fetch);
      const view = forward(attachment("2", "late.pdf"));
      await waitFor(() => expect(fetch).toHaveBeenCalledWith("/api/upload", expect.anything()));
      view.unmount();
      await act(async () => {
        upload.resolve(Response.json({ blob_id: "b", filename: "late.pdf", mime: "application/pdf", size: 8 }));
      });
      expect(useCompose.getState().attachments).toEqual([]);
      renderCompose();
      expect(await screen.findByRole("alert")).toHaveTextContent("late.pdf");
      expect(screen.getByRole("button", { name: /^send$/i })).toBeEnabled();
    });

    it("does not populate a replacement draft while the original is loading", async () => {
      const load = deferred<unknown>();
      rpcMock.mockReturnValue(load.promise);
      const uploads = serveFiles();
      renderCompose("/compose?forward=t1");
      await waitFor(() => expect(rpcMock).toHaveBeenCalled());
      act(() => {
        useCompose.getState().reset();
        useCompose.getState().setDraftId("replacement");
      });
      await act(async () => {
        load.resolve([["Email/get", { list: [{ ...original, attachments: [attachment("2", "late.pdf")] }] }, "1"]]);
      });
      expect(await screen.findByPlaceholderText(/subject/i)).toHaveValue("");
      expect(useCompose.getState().draftId).toBe("replacement");
      expect(uploads).toEqual([]);
    });

    it("waits for the agent hash and sends the file by hash", async () => {
      const hash = deferred<string>();
      const sha = "a".repeat(64);
      const hasher = vi.spyOn(hashing, "hashBlob").mockReturnValue(hash.promise);
      try {
        localityMock.mockResolvedValue("agent");
        callMock.mockImplementation(async (method, args) =>
          method === "Draft/set" ? { revision: "1:2" } : defaultCall(method, args),
        );
        const uploads = serveFiles();
        forward(attachment("2", "plan.pdf"));
        await waitFor(() => expect(hasher).toHaveBeenCalledWith(expect.any(File)));
        expect(screen.getByRole("button", { name: /^send$/i })).toBeDisabled();
        await act(async () => hash.resolve(sha));
        expect(useCompose.getState().attachments[0]?.pendingBytes).toBeInstanceOf(File);
        await userEvent.click(screen.getByRole("button", { name: /^send$/i }));
        await waitFor(() => expect(sent()).toMatchObject({
          attachments: [{ filename: "plan.pdf", sha256: sha }],
        }));
        expect(uploads).toEqual([]);
      } finally {
        hasher.mockRestore();
      }
    });

    it("does not add files to a message opened meanwhile", async () => {
      const gate = deferred<void>();
      const uploads = serveFiles(gate.promise);
      forward(attachment("2", "a.pdf"));
      await screen.findByText(/adding the attachments/i);
      act(() => useCompose.getState().reset());
      await act(async () => {
        gate.resolve();
        await new Promise((r) => setTimeout(r, 20));
      });
      expect(uploads).toEqual([]);
      expect(useCompose.getState().attachments).toEqual([]);
    });
  });

  it("does not attach the original files to a reply", async () => {
    rpcMock.mockResolvedValue([
      ["Email/get", { list: [{ ...original, attachments: [{ name: "a.pdf" }] }] }, "1"],
    ]);
    renderCompose("/compose?reply=t1");
    await screen.findByDisplayValue("Re: Plan");
    expect(screen.queryByText(/attachments/i)).toBeNull();
    expect(screen.getByRole("button", { name: /^send$/i })).toBeEnabled();
  });

  it("tells the inbox when the copy in Sent is missing", async () => {
    callMock.mockImplementation(async (method, args) =>
      method === "Email/send"
        ? { sent_at: 1, email_id: "", sent_copy_saved: false }
        : defaultCall(method, args),
    );
    renderCompose("/compose?reply=t1");
    await screen.findByDisplayValue("Re: Plan");
    await userEvent.click(screen.getByRole("button", { name: /^send$/i }));
    expect(await screen.findByText(/Inbox here.*sentCopyMissing/)).toBeInTheDocument();
  });

  it("saves an unfinished message before it opens the reply", async () => {
    useCompose.setState({ draftId: "old", subject: "Unfinished", dirty: true });
    renderCompose("/compose?reply=t1");
    await screen.findByDisplayValue("Re: Plan");
    expect(callMock).toHaveBeenCalledWith("Draft/set", {
      update: { old: expect.objectContaining({ subject: "Unfinished" }) },
    });
    await waitFor(() => expect(useCompose.getState().draftId).toBe("draft-1"));
  });

  it("keeps an unfinished message that could not be saved", async () => {
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    callMock.mockImplementation(async (method) => {
      if (method === "Draft/set") throw new Error("offline");
      return { list: [] };
    });
    useCompose.setState({ draftId: "old", subject: "Unfinished", dirty: true });
    renderCompose("/compose?reply=t1");
    await waitFor(() => expect(confirm).toHaveBeenCalled());
    expect(useCompose.getState()).toMatchObject({
      draftId: "old",
      subject: "Unfinished",
    });
    confirm.mockRestore();
  });

  it("ignores reply contents left in browser history by an older login", async () => {
    renderCompose({
      pathname: "/compose", search: "?reply=t1",
      state: { bodyHtml: "<p>old</p>", bodyText: "old", bcc: ["old@example.net"], cc: [] },
    });
    await screen.findByDisplayValue("Re: Plan");
    expect(useCompose.getState().bcc).toEqual([]);
    expect(useCompose.getState().bodyText).not.toContain("old");
  });

  it("keeps an unsaved recipient when replacing a draft is declined", async () => {
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    try {
      useCompose.getState().setTo(["pending@example.net"]);
      renderCompose("/compose?reply=t1");
      await waitFor(() => expect(confirm).toHaveBeenCalled());
      expect(useCompose.getState().to).toEqual(["pending@example.net"]);
    } finally {
      confirm.mockRestore();
    }
  });

  it("reports an original that cannot be loaded", async () => {
    rpcMock.mockRejectedValue(new Error("offline"));
    renderCompose("/compose?reply=t1");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      /could not load the original message/i,
    );
  });
});

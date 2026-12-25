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

import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Routes, Route } from "react-router";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";

const localityMock = vi.fn(async () => "panel");

const defaultCall = async (
  method: string,
  args?: Record<string, unknown>,
): Promise<Record<string, unknown>> => {
  void args;
  if (method === "Draft/set") {
    return { created: { tmp: { id: "draft-1", content_version: 1 } } };
  }
  if (method === "Identity/get") {
    return { list: [] };
  }
  return {};
};

const callMock = vi.fn(defaultCall);

vi.mock("@/lib/rpc", () => ({
  call: (method: string, args?: Record<string, unknown>) =>
    callMock(method, args),
  rpc: vi.fn(),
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
import * as openpgpCrypto from "@/lib/openpgpCrypto";

function renderCompose(initialEntry = "/compose", routePath = "/compose") {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[initialEntry]}>
        <Routes>
          <Route path={routePath} element={<Compose />} />
          <Route path="/inbox" element={<div>Inbox here</div>} />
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

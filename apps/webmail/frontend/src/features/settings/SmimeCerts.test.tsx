import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const callMock = vi.fn();

vi.mock("@/lib/rpc", () => ({
  call: (method: string, args?: Record<string, unknown>) =>
    callMock(method, args),
  RpcError: class RpcError extends Error {
    public readonly detail: string;
    constructor(_method: string, detail: string) {
      super(detail);
      this.name = "RpcError";
      this.detail = detail;
    }
  },
}));

import { SmimeCerts } from "./SmimeCerts";

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function renderSmimeCerts(client: QueryClient) {
  return render(
    <QueryClientProvider client={client}>
      <SmimeCerts />
    </QueryClientProvider>,
  );
}

describe("SmimeCerts", () => {
  beforeEach(() => {
    callMock.mockReset();
  });

  it("scrubs the passphrase without retaining it in React Query state", async () => {
    const upload = deferred<unknown>();
    callMock.mockImplementation((method: string) => {
      if (method === "Smime/cert/list") {
        return Promise.resolve({ certs: [] });
      }
      if (method === "Smime/cert/upload") {
        return upload.promise;
      }
      return Promise.resolve({});
    });
    const client = new QueryClient({
      defaultOptions: {
        queries: { retry: false },
        mutations: { retry: false },
      },
    });

    renderSmimeCerts(client);

    expect(
      await screen.findByText("No certificates uploaded yet."),
    ).toBeVisible();
    const user = userEvent.setup();
    await user.upload(
      screen.getByLabelText(/PKCS#12 file/i),
      new File([new Uint8Array([1, 2, 3])], "signing.p12", {
        type: "application/x-pkcs12",
      }),
    );
    const passphraseInput = screen.getByLabelText("Passphrase");
    await user.type(passphraseInput, "correct horse battery staple");
    await user.click(screen.getByRole("button", { name: "Upload" }));

    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith(
        "Smime/cert/upload",
        expect.objectContaining({
          passphrase: "correct horse battery staple",
        }),
      ),
    );
    expect(passphraseInput).toHaveValue("");
    expect(document.body.innerHTML).not.toContain(
      "correct horse battery staple",
    );
    expect(
      JSON.stringify(
        client
          .getMutationCache()
          .getAll()
          .map((mutation) => mutation.state.variables),
      ),
    ).not.toContain("correct horse battery staple");
    expect(
      JSON.stringify(
        client
          .getQueryCache()
          .getAll()
          .map((query) => query.state.data),
      ),
    ).not.toContain("correct horse battery staple");

    upload.resolve({ cert: null });
    await waitFor(() =>
      expect(screen.getByRole("button", { name: "Upload" })).toBeDisabled(),
    );
  });
});

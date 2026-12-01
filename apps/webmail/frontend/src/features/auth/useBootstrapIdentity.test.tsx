import { describe, it, expect, vi, beforeEach } from "vitest";
import { renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";

const callMock = vi.fn();
vi.mock("@/lib/rpc", () => ({
  call: (...args: unknown[]) => callMock(...args),
}));

import { useBootstrapIdentity } from "./useBootstrapIdentity";
import { useAuth } from "./authStore";

function wrapper() {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={qc}>{children}</QueryClientProvider>
  );
}

describe("useBootstrapIdentity", () => {
  beforeEach(() => {
    callMock.mockReset();
    useAuth.setState({ ownerEmail: null });
  });

  it("creates a default identity from the owner address when none exists", async () => {
    useAuth.setState({ ownerEmail: "owner@example.com" });
    callMock.mockImplementation((method: string) => {
      if (method === "Identity/get") return Promise.resolve({ list: [] });
      if (method === "Identity/set") {
        return Promise.resolve({
          created: { default: { id: "id-1" } },
          not_created: {},
        });
      }
      return Promise.resolve({});
    });

    renderHook(() => useBootstrapIdentity(), { wrapper: wrapper() });

    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith(
        "Identity/set",
        expect.objectContaining({
          create: {
            default: expect.objectContaining({
              from_email: "owner@example.com",
              display_name: "owner",
              is_default: true,
            }),
          },
        }),
      ),
    );
  });

  it("does not create when an identity already exists", async () => {
    useAuth.setState({ ownerEmail: "user@example.net" });
    callMock.mockImplementation((method: string) => {
      if (method === "Identity/get") {
        return Promise.resolve({ list: [{ id: "id-1" }] });
      }
      return Promise.resolve({});
    });

    renderHook(() => useBootstrapIdentity(), { wrapper: wrapper() });

    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith("Identity/get", {}),
    );
    expect(callMock).not.toHaveBeenCalledWith(
      "Identity/set",
      expect.anything(),
    );
  });

  it("rehydrates the owner email from Session/me after a reload", async () => {
    callMock.mockImplementation((method: string) => {
      if (method === "Session/me") {
        return Promise.resolve({
          email: "rehydrated@example.net",
        });
      }
      if (method === "Identity/get") {
        return Promise.resolve({ list: [{ id: "id-1" }] });
      }
      return Promise.resolve({});
    });

    renderHook(() => useBootstrapIdentity(), { wrapper: wrapper() });

    await waitFor(() =>
      expect(useAuth.getState().ownerEmail).toBe("rehydrated@example.net"),
    );
  });

  it("does not retry after a successful create in the same mount", async () => {
    useAuth.setState({ ownerEmail: "first@example.net" });
    callMock.mockImplementation((method: string) => {
      if (method === "Identity/get") return Promise.resolve({ list: [] });
      if (method === "Identity/set") {
        return Promise.resolve({
          created: { default: { id: "id-1" } },
          not_created: {},
        });
      }
      return Promise.resolve({});
    });

    const { rerender } = renderHook(() => useBootstrapIdentity(), {
      wrapper: wrapper(),
    });

    await waitFor(() =>
      expect(callMock).toHaveBeenCalledWith(
        "Identity/set",
        expect.anything(),
      ),
    );
    useAuth.setState({ ownerEmail: "second@example.net" });
    rerender();

    expect(
      callMock.mock.calls.filter(([method]) => method === "Identity/set"),
    ).toHaveLength(1);
  });

  it("retries after an Identity/set suboperation rejection", async () => {
    useAuth.setState({ ownerEmail: "bad@example.net" });
    callMock.mockImplementation((method: string) => {
      if (method === "Identity/get") return Promise.resolve({ list: [] });
      if (method === "Identity/set") {
        const callCount = callMock.mock.calls.filter(
          ([name]) => name === "Identity/set",
        ).length;
        if (callCount === 1) {
          return Promise.resolve({
            created: {},
            not_created: { default: { type: "fromNotAllowed" } },
          });
        }
        return Promise.resolve({
          created: { default: { id: "id-2" } },
          not_created: {},
        });
      }
      return Promise.resolve({});
    });

    const { rerender } = renderHook(() => useBootstrapIdentity(), {
      wrapper: wrapper(),
    });

    await waitFor(() =>
      expect(
        callMock.mock.calls.filter(([method]) => method === "Identity/set"),
      ).toHaveLength(1),
    );
    useAuth.setState({ ownerEmail: "good@example.net" });
    rerender();

    await waitFor(() =>
      expect(
        callMock.mock.calls.filter(([method]) => method === "Identity/set"),
      ).toHaveLength(2),
    );
  });
});

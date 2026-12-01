import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, renderHook, waitFor } from "@testing-library/react";

const api = vi.hoisted(() => ({ get: vi.fn() }));

vi.mock("../lib/api/account", () => ({ usage: api }));

import { useQuota } from "./useQuota";

const summary = { domains: { used: 2, limit: 2, unlimited: false, percent: 100 } };

describe("useQuota", () => {
  beforeEach(() => {
    api.get.mockReset();
  });

  it("reports the limit once usage has loaded", async () => {
    api.get.mockResolvedValue({ data: { quota_summary: summary } });
    const { result } = renderHook(() => useQuota());

    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.atLimit("domains")).toBe(true);
    expect(result.current.remainingLabel("domains")).toBe("2 of 2 used");
    expect(result.current.error).toBeNull();
  });

  it("says so when the limits could not be read, and clears it after a good refresh", async () => {
    api.get.mockRejectedValueOnce(new Error("boom")).mockResolvedValue({ data: { quota_summary: summary } });
    const { result } = renderHook(() => useQuota());

    await waitFor(() => expect(result.current.error).toBe("Could not check your plan limits. Reload the page to try again."));
    expect(result.current.atLimit("domains")).toBe(false);

    act(() => result.current.refresh());
    await waitFor(() => expect(result.current.error).toBeNull());
    expect(result.current.atLimit("domains")).toBe(true);
  });
});

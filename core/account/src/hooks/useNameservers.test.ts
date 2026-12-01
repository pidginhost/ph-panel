import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, renderHook } from "@testing-library/react";

const api = vi.hoisted(() => ({ list: vi.fn() }));
vi.mock("../lib/api/account", () => ({ nameservers: api }));

import { useNameservers } from "./useNameservers";

const stale = {
  domain_id: "d1", name: "example.test", status: "unknown", observed_ns: [],
  sole_parent: false, checked_at: null, stale: true, error: "",
};
const fleet = (domains: object[]) => ({ data: { configured: true, nameservers: ["ns1.example.test"], domains } });

beforeEach(() => {
  vi.useFakeTimers();
  vi.resetAllMocks();
});

afterEach(() => vi.useRealTimers());

it("polls every 5 seconds while a check is pending and stops when it is done", async () => {
  api.list.mockResolvedValueOnce(fleet([stale])).mockResolvedValue(fleet([{ ...stale, status: "pointed", stale: false }]));
  const hook = renderHook(() => useNameservers());
  await act(() => Promise.resolve());
  expect(hook.result.current?.domains[0].stale).toBe(true);

  await act(() => vi.advanceTimersByTimeAsync(5000));
  expect(hook.result.current?.domains[0].status).toBe("pointed");
  await act(() => vi.advanceTimersByTimeAsync(60000));
  expect(api.list).toHaveBeenCalledTimes(2);
  hook.unmount();
});

it("backs off when the endpoint keeps failing", async () => {
  api.list.mockRejectedValue(new Error("delegation_unavailable"));
  const hook = renderHook(() => useNameservers());
  await act(() => Promise.resolve());

  // Retries follow after 10 s and 20 s, not every 5 s.
  await act(() => vi.advanceTimersByTimeAsync(30000));
  expect(api.list).toHaveBeenCalledTimes(3);
  // The wait is capped at 60 s.
  await act(() => vi.advanceTimersByTimeAsync(10 * 60000));
  expect(api.list).toHaveBeenCalledTimes(13);
  hook.unmount();
});

it("returns to the 5 second poll once the endpoint answers again", async () => {
  api.list.mockRejectedValueOnce(new Error("temporary")).mockResolvedValue(fleet([stale]));
  const hook = renderHook(() => useNameservers());
  await act(() => Promise.resolve());

  await act(() => vi.advanceTimersByTimeAsync(10000));
  expect(api.list).toHaveBeenCalledTimes(2);
  await act(() => vi.advanceTimersByTimeAsync(5000));
  expect(api.list).toHaveBeenCalledTimes(3);
  hook.unmount();
});

it("reads once without polling when the caller shows no check status", async () => {
  api.list.mockResolvedValue(fleet([stale]));
  const hook = renderHook(() => useNameservers({ poll: false }));
  await act(() => Promise.resolve());
  expect(hook.result.current?.nameservers).toEqual(["ns1.example.test"]);

  await act(() => vi.advanceTimersByTimeAsync(60000));
  expect(api.list).toHaveBeenCalledTimes(1);
  hook.unmount();
});

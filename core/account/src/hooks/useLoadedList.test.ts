import { describe, expect, it, vi } from "vitest";
import { act, renderHook, waitFor } from "@testing-library/react";
import { useLoadedList } from "@phpanel/core-shared/hooks/useLoadedList";

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: Error) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

describe("useLoadedList", () => {
  it("loads on mount", async () => {
    const load = vi.fn().mockResolvedValue({ data: ["a"] });
    const { result } = renderHook(() => useLoadedList(load, "fallback"));
    expect(result.current.loading).toBe(true);
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.items).toEqual(["a"]);
    expect(result.current.error).toBeNull();
  });

  it("keeps the newest answer when an older one lands later", async () => {
    const first = deferred<{ data: string[] }>();
    const second = deferred<{ data: string[] }>();
    const load = vi.fn().mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise);
    const { result } = renderHook(() => useLoadedList(load, "fallback"));

    act(() => result.current.reload());
    await act(async () => second.resolve({ data: ["new"] }));
    await act(async () => first.resolve({ data: ["old"] }));
    expect(result.current.items).toEqual(["new"]);
  });

  it("ignores an older failure after a newer success", async () => {
    const first = deferred<{ data: string[] }>();
    const load = vi.fn().mockReturnValueOnce(first.promise).mockResolvedValueOnce({ data: ["new"] });
    const { result } = renderHook(() => useLoadedList(load, "fallback"));

    act(() => result.current.reload());
    await waitFor(() => expect(result.current.items).toEqual(["new"]));
    await act(async () => first.reject(new Error("old failure")));
    expect(result.current.error).toBeNull();
    expect(result.current.items).toEqual(["new"]);
  });

  it("keeps the rows already shown and reports the error when a refresh fails", async () => {
    const load = vi.fn()
      .mockResolvedValueOnce({ data: ["a"] })
      .mockRejectedValueOnce(new Error("list unavailable"))
      .mockRejectedValueOnce(new Error());
    const { result } = renderHook(() => useLoadedList(load, "fallback"));
    await waitFor(() => expect(result.current.items).toEqual(["a"]));

    act(() => result.current.reload());
    await waitFor(() => expect(result.current.error).toBe("list unavailable"));
    expect(result.current.items).toEqual(["a"]);

    act(() => result.current.reload());
    await waitFor(() => expect(result.current.error).toBe("fallback"));
    expect(result.current.items).toEqual(["a"]);
  });

  // Rows of another filter or record must not sit under the new one's error.
  it("drops the rows of the previous query when a new query fails", async () => {
    const first = vi.fn().mockResolvedValue({ data: ["a"] });
    const second = vi.fn().mockRejectedValue(new Error("list unavailable"));
    const { result, rerender } = renderHook(({ load }) => useLoadedList(load, "fallback"), {
      initialProps: { load: first },
    });
    await waitFor(() => expect(result.current.items).toEqual(["a"]));

    rerender({ load: second });
    await waitFor(() => expect(result.current.error).toBe("list unavailable"));
    expect(result.current.items).toEqual([]);
  });

  it("ignores a reload captured by an action on the previous record", async () => {
    const first = vi.fn().mockResolvedValue({ data: ["first"] });
    const pending = deferred<{ data: string[] }>();
    const second = vi.fn().mockReturnValue(pending.promise);
    const { result, rerender } = renderHook(({ load }) => useLoadedList(load, "fallback"), {
      initialProps: { load: first },
    });
    await waitFor(() => expect(result.current.items).toEqual(["first"]));
    const oldReload = result.current.reload;
    rerender({ load: second });
    expect(result.current.items).toEqual([]);
    act(oldReload);
    await act(async () => pending.resolve({ data: ["second"] }));
    expect(first).toHaveBeenCalledTimes(1);
    expect(result.current.items).toEqual(["second"]);
  });

  it("does not load again after unmount", async () => {
    const load = vi.fn().mockResolvedValue({ data: [] });
    const { result, unmount } = renderHook(() => useLoadedList(load, "fallback"));
    await waitFor(() => expect(result.current.loading).toBe(false));
    const reload = result.current.reload;
    unmount();
    reload();
    expect(load).toHaveBeenCalledTimes(1);
  });

  // Pages pass a translated fallback, which is a new string after a language switch.
  it("does not load again when only the fallback text changes", async () => {
    const load = vi.fn().mockResolvedValue({ data: ["a"] });
    const { result, rerender } = renderHook(({ fallback }) => useLoadedList(load, fallback), {
      initialProps: { fallback: "Could not load" },
    });
    await waitFor(() => expect(result.current.loading).toBe(false));

    rerender({ fallback: "Nu s-a putut incarca" });
    expect(load).toHaveBeenCalledTimes(1);

    // A later failure uses the text of the current language.
    load.mockRejectedValueOnce(new Error(""));
    act(() => result.current.reload());
    await waitFor(() => expect(result.current.error).toBe("Nu s-a putut incarca"));
  });
});

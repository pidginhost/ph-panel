import { describe, expect, it, vi } from "vitest";
import { createSingleFlight } from "./single-flight";

describe("createSingleFlight", () => {
  it("shares an active task and allows a later retry", async () => {
    let finish: (() => void) | undefined;
    const task = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          finish = resolve;
        }),
    );
    const run = createSingleFlight();

    const first = run(task);
    const second = run(task);

    await Promise.resolve();
    expect(task).toHaveBeenCalledOnce();
    expect(second).toBe(first);

    finish?.();
    await first;

    const retry = run(task);
    await Promise.resolve();
    expect(task).toHaveBeenCalledTimes(2);
    finish?.();
    await retry;
  });
});

import { beforeEach, describe, expect, it, vi } from "vitest";
import { comboString, KeyboardRegistry } from "./keyboard";

let reg: KeyboardRegistry;

beforeEach(() => {
  reg = new KeyboardRegistry();
});

describe("KeyboardRegistry.register / dispatch", () => {
  it("fires a handler whose combo and scope match", () => {
    const handler = vi.fn();
    reg.register({ combo: "c", handler, scope: "*", description: "compose" });
    const e = new KeyboardEvent("keydown", { key: "c" });
    expect(reg.dispatch(e, "inbox")).toBe(true);
    expect(handler).toHaveBeenCalledTimes(1);
  });

  it("does not fire when the scope does not match", () => {
    const handler = vi.fn();
    reg.register({ combo: "c", handler, scope: "settings", description: "x" });
    const e = new KeyboardEvent("keydown", { key: "c" });
    expect(reg.dispatch(e, "inbox")).toBe(false);
    expect(handler).not.toHaveBeenCalled();
  });

  it("skips when target is an <input> element", () => {
    const handler = vi.fn();
    reg.register({ combo: "c", handler, scope: "*", description: "x" });
    const input = document.createElement("input");
    document.body.appendChild(input);
    const e = new KeyboardEvent("keydown", { key: "c" });
    Object.defineProperty(e, "target", { value: input });
    expect(reg.dispatch(e, "inbox")).toBe(false);
    expect(handler).not.toHaveBeenCalled();
    input.remove();
  });

  it("respects the predicate when present", () => {
    const handler = vi.fn();
    reg.register({
      combo: "c",
      handler,
      scope: "*",
      description: "x",
      predicate: () => false,
    });
    reg.dispatch(new KeyboardEvent("keydown", { key: "c" }), "inbox");
    expect(handler).not.toHaveBeenCalled();
  });

  it("unregister removes the handler", () => {
    const handler = vi.fn();
    const off = reg.register({ combo: "c", handler, scope: "*", description: "x" });
    off();
    reg.dispatch(new KeyboardEvent("keydown", { key: "c" }), "inbox");
    expect(handler).not.toHaveBeenCalled();
  });

  it("list() returns a snapshot copy", () => {
    reg.register({ combo: "c", handler: () => {}, scope: "*", description: "x" });
    const snap = reg.list();
    snap.length = 0;
    expect(reg.list()).toHaveLength(1);
  });
});

describe("comboString", () => {
  it("orders modifiers Meta+Ctrl+Alt+Shift+Key", () => {
    const e = new KeyboardEvent("keydown", {
      key: "k",
      metaKey: true,
      ctrlKey: true,
      altKey: true,
      shiftKey: true,
    });
    expect(comboString(e)).toBe("Meta+Ctrl+Alt+Shift+k");
  });

  it("emits the bare key when no modifiers are held", () => {
    expect(comboString(new KeyboardEvent("keydown", { key: "j" }))).toBe("j");
  });

  it("emits a single modifier when only one is held", () => {
    expect(
      comboString(new KeyboardEvent("keydown", { key: "k", metaKey: true })),
    ).toBe("Meta+k");
  });
});

import { afterEach, describe, expect, it, vi } from "vitest";
import { waitFor } from "@testing-library/react";

import i18n, { setLanguage, STORAGE_KEY } from "@/i18n";

describe("i18n", () => {
  afterEach(async () => {
    vi.restoreAllMocks();
    await i18n.changeLanguage("en");
  });

  it("persists language choices through window localStorage", async () => {
    const globalDescriptor = Object.getOwnPropertyDescriptor(
      globalThis,
      "localStorage",
    );
    const windowDescriptor = Object.getOwnPropertyDescriptor(
      window,
      "localStorage",
    );
    const store = new Map<string, string>();
    const storage = {
      getItem: vi.fn((key: string) => store.get(key) ?? null),
      setItem: vi.fn((key: string, value: string) => {
        store.set(key, value);
      }),
      removeItem: vi.fn((key: string) => {
        store.delete(key);
      }),
      clear: vi.fn(() => {
        store.clear();
      }),
      key: vi.fn((index: number) => Array.from(store.keys())[index] ?? null),
      get length() {
        return store.size;
      },
    } satisfies Storage;

    Object.defineProperty(globalThis, "localStorage", {
      configurable: true,
      get: () => {
        throw new Error("global localStorage should not be used");
      },
    });
    Object.defineProperty(window, "localStorage", {
      configurable: true,
      value: storage,
    });

    try {
      setLanguage("ro");

      expect(storage.setItem).toHaveBeenCalledWith(STORAGE_KEY, "ro");
      await waitFor(() => expect(i18n.language).toBe("ro"));
    } finally {
      if (globalDescriptor) {
        Object.defineProperty(globalThis, "localStorage", globalDescriptor);
      } else {
        Reflect.deleteProperty(globalThis, "localStorage");
      }
      if (windowDescriptor) {
        Object.defineProperty(window, "localStorage", windowDescriptor);
      }
    }
  });
});

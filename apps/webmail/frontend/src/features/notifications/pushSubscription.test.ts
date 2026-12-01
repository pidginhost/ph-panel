// Push subscription helper tests. Focus on the parts that do not
// need a real ServiceWorkerRegistration: the public-key fetch, the
// base64url decode, and the runtime-support detection.

import { afterEach, describe, expect, it, vi } from "vitest";

const rpc = vi.hoisted(() => ({
  call: vi.fn(),
}));

vi.mock("@/lib/rpc", () => rpc);

import {
  currentStatus,
  detectPushSupport,
  disableNotifications,
  enableNotifications,
  fetchPublicKey,
  urlBase64ToUint8Array,
} from "./pushSubscription";

const realFetch = global.fetch;
const realNavigator = global.navigator;
const realNotification = global.Notification;
const realPushManager = window.PushManager;

function mockFetch(responses: Array<Partial<Response>>): void {
  let i = 0;
  global.fetch = vi.fn(async () => {
    const next = responses[Math.min(i, responses.length - 1)];
    i += 1;
    return next as Response;
  }) as unknown as typeof fetch;
}

afterEach(() => {
  global.fetch = realFetch;
  rpc.call.mockReset();
  Object.defineProperty(global, "navigator", {
    value: realNavigator,
    configurable: true,
  });
  Object.defineProperty(global, "Notification", {
    value: realNotification,
    configurable: true,
  });
  Object.defineProperty(window, "PushManager", {
    value: realPushManager,
    configurable: true,
  });
});

function installNotification(permission: NotificationPermission): void {
  Object.defineProperty(global, "Notification", {
    value: {
      permission,
      requestPermission: vi.fn(async () => permission),
    },
    configurable: true,
  });
}

function installPushManager(): {
  getSubscription: ReturnType<typeof vi.fn>;
  subscribe: ReturnType<typeof vi.fn>;
} {
  Object.defineProperty(window, "PushManager", {
    value: class PushManager {},
    configurable: true,
  });
  const pushManager = {
    getSubscription: vi.fn(),
    subscribe: vi.fn(),
  };
  Object.defineProperty(global, "navigator", {
    value: {
      userAgent: "tests",
      serviceWorker: {
        ready: Promise.resolve({ pushManager }),
        getRegistration: vi.fn(async () => ({ pushManager })),
      },
    },
    configurable: true,
  });
  return pushManager;
}

describe("urlBase64ToUint8Array", () => {
  it("decodes unpadded base64url into raw bytes", () => {
    const out = urlBase64ToUint8Array("AAEC");
    expect(Array.from(out)).toEqual([0, 1, 2]);
  });

  it("handles base64url specific characters", () => {
    const out = urlBase64ToUint8Array("-_8");
    expect(Array.from(out)).toEqual([0xfb, 0xff]);
  });
});

describe("fetchPublicKey", () => {
  it("returns the public_key field on 200", async () => {
    mockFetch([
      {
        ok: true,
        status: 200,
        json: async () => ({ public_key: "abc" }),
      } as Partial<Response>,
    ]);
    const got = await fetchPublicKey();
    expect(got).toBe("abc");
  });

  it("returns null on 503 (deployment without VAPID)", async () => {
    mockFetch([{ ok: false, status: 503 } as Partial<Response>]);
    const got = await fetchPublicKey();
    expect(got).toBeNull();
  });

  it("throws on unexpected non-2xx", async () => {
    mockFetch([{ ok: false, status: 500 } as Partial<Response>]);
    await expect(fetchPublicKey()).rejects.toThrow(/HTTP 500/);
  });
});

describe("detectPushSupport", () => {
  it("reports unsupported when service workers are missing", async () => {
    Object.defineProperty(global, "navigator", {
      value: { userAgent: "tests" },
      configurable: true,
    });
    const got = await detectPushSupport();
    expect(got.kind).toBe("unsupported");
  });

  it("reports unsupported instead of waiting forever when no worker is registered", async () => {
    installNotification("default");
    Object.defineProperty(window, "PushManager", {
      value: class PushManager {},
      configurable: true,
    });
    Object.defineProperty(global, "navigator", {
      value: {
        userAgent: "tests",
        serviceWorker: {
          getRegistration: vi.fn(async () => undefined),
        },
      },
      configurable: true,
    });
    const got = await detectPushSupport();
    expect(got).toEqual({
      kind: "unsupported",
      reason: "service worker is not registered",
    });
  });
});

describe("currentStatus", () => {
  it("returns disabled when service workers are missing", async () => {
    installNotification("default");
    Object.defineProperty(global, "navigator", {
      value: { userAgent: "tests" },
      configurable: true,
    });
    await expect(currentStatus()).resolves.toEqual({ kind: "disabled" });
  });
});

describe("enableNotifications", () => {
  it("deletes an existing backend row before replacing the browser subscription", async () => {
    installNotification("granted");
    const pushManager = installPushManager();
    const oldSub = {
      endpoint: "https://push.example/old",
      unsubscribe: vi.fn(async () => true),
    };
    const newSub = {
      endpoint: "https://push.example/new",
      unsubscribe: vi.fn(async () => true),
      toJSON: () => ({
        keys: {
          p256dh: "p256dh-key",
          auth: "auth-key",
        },
      }),
    };
    pushManager.getSubscription.mockResolvedValue(oldSub);
    pushManager.subscribe.mockResolvedValue(newSub);
    rpc.call.mockResolvedValue({});

    const endpoint = await enableNotifications("AAEC");

    expect(endpoint).toBe("https://push.example/new");
    expect(rpc.call).toHaveBeenNthCalledWith(1, "PushSubscription/delete", {
      endpoint: "https://push.example/old",
    });
    expect(oldSub.unsubscribe).toHaveBeenCalledOnce();
    expect(rpc.call).toHaveBeenNthCalledWith(
      2,
      "PushSubscription/upsert",
      expect.objectContaining({
        endpoint: "https://push.example/new",
        p256dh: "p256dh-key",
        auth: "auth-key",
      }),
    );
  });

  it("unsubscribes the new browser subscription when backend registration fails", async () => {
    installNotification("granted");
    const pushManager = installPushManager();
    const newSub = {
      endpoint: "https://push.example/new",
      unsubscribe: vi.fn(async () => true),
      toJSON: () => ({
        keys: {
          p256dh: "p256dh-key",
          auth: "auth-key",
        },
      }),
    };
    pushManager.getSubscription.mockResolvedValue(null);
    pushManager.subscribe.mockResolvedValue(newSub);
    rpc.call.mockRejectedValue(new Error("backend down"));

    await expect(enableNotifications("AAEC")).rejects.toThrow("backend down");
    expect(newSub.unsubscribe).toHaveBeenCalledOnce();
  });
});

describe("disableNotifications", () => {
  it("does not unsubscribe the browser when backend deletion fails", async () => {
    installNotification("granted");
    const pushManager = installPushManager();
    const sub = {
      endpoint: "https://push.example/old",
      unsubscribe: vi.fn(async () => true),
    };
    pushManager.getSubscription.mockResolvedValue(sub);
    rpc.call.mockRejectedValue(new Error("backend down"));

    await expect(disableNotifications()).rejects.toThrow("backend down");
    expect(rpc.call).toHaveBeenCalledWith("PushSubscription/delete", {
      endpoint: "https://push.example/old",
    });
    expect(sub.unsubscribe).not.toHaveBeenCalled();
  });
});

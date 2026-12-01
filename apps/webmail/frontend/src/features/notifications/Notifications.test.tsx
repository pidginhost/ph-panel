// Notifications panel test.
//
// Mocks the push helper module so we exercise the UI without a real
// PushManager / ServiceWorkerRegistration. The mock walks through the
// kinds the panel renders differently for: loading, supported +
// subscribed, supported + not-subscribed, denied, disabled-on-server.

import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Notifications } from "./Notifications";

const helper = vi.hoisted(() => ({
  detectPushSupport: vi.fn(),
  currentStatus: vi.fn(),
  enableNotifications: vi.fn(),
  disableNotifications: vi.fn(),
}));

vi.mock("./pushSubscription", () => helper);

afterEach(() => {
  Object.values(helper).forEach((fn) => (fn as ReturnType<typeof vi.fn>).mockReset());
});

describe("Notifications panel", () => {
  it("shows server-disabled message when VAPID is unset", async () => {
    helper.detectPushSupport.mockResolvedValue({ kind: "disabled-on-server" });
    helper.currentStatus.mockResolvedValue({ kind: "not-subscribed" });
    render(<Notifications />);
    expect(
      await screen.findByText(/Web push notifications are not configured/i),
    ).toBeInTheDocument();
  });

  it("offers an Enable button when supported and not subscribed", async () => {
    helper.detectPushSupport.mockResolvedValue({
      kind: "supported",
      publicKey: "k",
    });
    helper.currentStatus.mockResolvedValue({ kind: "not-subscribed" });
    render(<Notifications />);
    const btn = await screen.findByRole("button", {
      name: /enable notifications/i,
    });
    expect(btn).toBeEnabled();
  });

  it("calls enableNotifications when the user clicks Enable", async () => {
    helper.detectPushSupport.mockResolvedValueOnce({
      kind: "supported",
      publicKey: "k",
    });
    helper.currentStatus.mockResolvedValueOnce({ kind: "not-subscribed" });
    helper.enableNotifications.mockResolvedValue("https://push.example/x");
    helper.detectPushSupport.mockResolvedValueOnce({
      kind: "supported",
      publicKey: "k",
    });
    helper.currentStatus.mockResolvedValueOnce({
      kind: "subscribed",
      endpoint: "https://push.example/x",
    });
    render(<Notifications />);
    const btn = await screen.findByRole("button", {
      name: /enable notifications/i,
    });
    await userEvent.click(btn);
    await waitFor(() => {
      expect(helper.enableNotifications).toHaveBeenCalledWith("k");
    });
    expect(
      await screen.findByText(/Notifications are enabled for this browser/i),
    ).toBeInTheDocument();
  });

  it("renders denied state when permission is blocked", async () => {
    helper.detectPushSupport.mockResolvedValue({
      kind: "supported",
      publicKey: "k",
    });
    helper.currentStatus.mockResolvedValue({ kind: "denied" });
    render(<Notifications />);
    expect(
      await screen.findByText(/Browser notifications are blocked/i),
    ).toBeInTheDocument();
  });

  it("offers a Disable button when already subscribed", async () => {
    helper.detectPushSupport.mockResolvedValueOnce({
      kind: "supported",
      publicKey: "k",
    });
    helper.currentStatus.mockResolvedValueOnce({
      kind: "subscribed",
      endpoint: "https://push.example/x",
    });
    helper.disableNotifications.mockResolvedValue(undefined);
    helper.detectPushSupport.mockResolvedValueOnce({
      kind: "supported",
      publicKey: "k",
    });
    helper.currentStatus.mockResolvedValueOnce({ kind: "not-subscribed" });
    render(<Notifications />);
    const btn = await screen.findByRole("button", {
      name: /disable notifications/i,
    });
    await userEvent.click(btn);
    await waitFor(() => {
      expect(helper.disableNotifications).toHaveBeenCalled();
    });
    expect(
      await screen.findByRole("button", { name: /enable notifications/i }),
    ).toBeInTheDocument();
  });
});

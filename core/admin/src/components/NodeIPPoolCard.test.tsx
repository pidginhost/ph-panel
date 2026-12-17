import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const api = vi.hoisted(() => ({
  ipAddresses: vi.fn(),
  addIPAddress: vi.fn(),
  updateIPAddress: vi.fn(),
  deleteIPAddress: vi.fn(),
  setIPAddressPTR: vi.fn(),
}));
const toast = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }));

vi.mock("../lib/api/admin", () => ({ nodes: api }));
vi.mock("sonner", () => ({ toast }));

import { NodeIPPoolCard } from "./NodeIPPoolCard";

const ok = { name: "Reverse DNS", status: "ok" as const };
const held = {
  id: "ip1", node_id: "n1", address: "203.0.113.10", hostname: "mx1.example.test", account_id: "a1",
  account_domain: "shop.example.test", on_host: true, reverse_dns: ok, dnsbl: { name: "Mail DNSBL", status: "ok" as const },
};
const free = {
  id: "ip2", node_id: "n1", address: "2001:db8::10", hostname: "", on_host: false,
  reverse_dns: { name: "Reverse DNS", status: "pending" as const }, dnsbl: { name: "Mail DNSBL", status: "warn" as const },
};

function renderCard() {
  return render(<TooltipProvider><NodeIPPoolCard nodeId="n1" /></TooltipProvider>);
}

beforeEach(() => {
  for (const mock of Object.values(api)) mock.mockReset().mockResolvedValue({ data: null });
  toast.success.mockReset();
  toast.error.mockReset();
  api.ipAddresses.mockResolvedValue({ data: [held, free] });
});

afterEach(async () => {
  await i18n.changeLanguage("en");
});

describe("NodeIPPoolCard", () => {
  it("shows who holds each address and whether the node carries it", async () => {
    renderCard();

    const items = await screen.findAllByRole("listitem");
    expect(within(items[0]).getByText("shop.example.test")).toBeInTheDocument();
    expect(within(items[0]).getByText("On this node")).toBeInTheDocument();
    expect(within(items[1]).getByText("Free")).toBeInTheDocument();
    expect(within(items[1]).getByText("Not on this node")).toBeInTheDocument();
    // Only a free address can be removed, and only a named one can get a PTR record.
    expect(within(items[0]).queryByRole("button", { name: "Remove 203.0.113.10" })).not.toBeInTheDocument();
    expect(within(items[1]).getByRole("button", { name: "Remove 2001:db8::10" })).toBeInTheDocument();
    expect(within(items[0]).getByRole("button", { name: "Set PTR record" })).toBeInTheDocument();
    expect(within(items[1]).queryByRole("button", { name: "Set PTR record" })).not.toBeInTheDocument();
    expect(rawKeys(["shop.example.test", "mx1.example.test"])).toEqual([]);
  });

  it("identifies a holder without a main domain and blocks PTR changes for unsaved names", async () => {
    api.ipAddresses.mockResolvedValue({ data: [{ ...held, account_domain: "" }] });
    const user = userEvent.setup();
    renderCard();
    const item = await screen.findByRole("listitem");
    expect(within(item).getByText(held.account_id)).toBeInTheDocument();
    await user.clear(within(item).getByLabelText("Reverse DNS name for 203.0.113.10"));
    expect(within(item).getByRole("button", { name: "Set PTR record" })).toBeDisabled();
  });

  it("adds an address and reloads the pool", async () => {
    const user = userEvent.setup();
    renderCard();
    await screen.findAllByRole("listitem");

    await user.type(screen.getByLabelText("Address"), " 198.51.100.4 ");
    await user.type(screen.getByLabelText("Reverse DNS name"), "mx2.example.test");
    await user.click(screen.getByRole("button", { name: "Add address" }));

    await waitFor(() => expect(api.addIPAddress).toHaveBeenCalledWith("n1", "198.51.100.4", "mx2.example.test"));
    expect(api.ipAddresses).toHaveBeenCalledTimes(2);
    expect(screen.getByLabelText("Address")).toHaveValue("");
  });

  it("keeps the form when the server refuses the address", async () => {
    const user = userEvent.setup();
    api.addIPAddress.mockRejectedValue(new Error("The node does not carry this address."));
    renderCard();
    await screen.findAllByRole("listitem");

    await user.type(screen.getByLabelText("Address"), "198.51.100.5");
    await user.click(screen.getByRole("button", { name: "Add address" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("The node does not carry this address."));
    expect(screen.getByLabelText("Address")).toHaveValue("198.51.100.5");
  });

  it("saves a changed reverse DNS name", async () => {
    const user = userEvent.setup();
    renderCard();
    const items = await screen.findAllByRole("listitem");

    const input = within(items[1]).getByLabelText("Reverse DNS name for 2001:db8::10");
    await user.type(input, "mx6.example.test");
    await user.click(within(items[1]).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(api.updateIPAddress).toHaveBeenCalledWith("n1", "ip2", "mx6.example.test"));
  });

  it("is translated in Romanian", async () => {
    await i18n.changeLanguage("ro");
    renderCard();
    await screen.findAllByRole("listitem");

    expect(screen.getByText("Liber")).toBeInTheDocument();
    expect(rawKeys(["shop.example.test", "mx1.example.test"])).toEqual([]);
  });
});

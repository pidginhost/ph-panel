import { beforeEach, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen } from "@testing-library/react";
import type { OwnershipView } from "../lib/api/account";

const api = vi.hoisted(() => ({ get: vi.fn(), checkNow: vi.fn() }));
const toast = vi.hoisted(() => ({ error: vi.fn(), success: vi.fn() }));
vi.mock("../lib/api/account", () => ({ ownership: api }));
vi.mock("sonner", () => ({ toast }));

import i18n from "@phpanel/core-shared/i18n";
import { DomainOwnershipPanel } from "./DomainOwnershipPanel";

const pending: OwnershipView = {
  domain_id: "d1", name: "example.test", verified: false, via: "", verified_at: null,
  txt_name: "_phpanel-verify.example.test", txt_value: "phpanel-verify=0123abcd",
};

beforeEach(() => {
  vi.resetAllMocks();
  api.get.mockResolvedValue({ data: pending });
});

it("shows the TXT record that verifies the domain and that mail waits for it", async () => {
  const panel = render(<DomainOwnershipPanel domainId="d1" onVerified={() => {}} />);
  await act(() => Promise.resolve());
  expect(screen.getByText("Verify that you own this domain")).toBeInTheDocument();
  expect(screen.getByText(/Mail for this domain stays off/)).toBeInTheDocument();
  expect(screen.getByText("_phpanel-verify.example.test")).toBeInTheDocument();
  expect(screen.getByText("phpanel-verify=0123abcd")).toBeInTheDocument();
  panel.unmount();
});

it("reports a verification found by Check now", async () => {
  const onVerified = vi.fn();
  api.checkNow.mockResolvedValue({ data: { ...pending, verified: true, via: "txt", verified_at: "2026-12-17T10:00:00Z" } });
  const panel = render(<DomainOwnershipPanel domainId="d1" onVerified={onVerified} />);
  await act(() => Promise.resolve());
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Check now" })); });
  expect(api.checkNow).toHaveBeenCalledWith("d1");
  expect(onVerified).toHaveBeenCalledWith("2026-12-17T10:00:00Z", "txt");
  panel.unmount();
});

it("says when nothing was found yet and when to try again", async () => {
  api.checkNow.mockResolvedValueOnce({ data: pending });
  const panel = render(<DomainOwnershipPanel domainId="d1" onVerified={() => {}} />);
  await act(() => Promise.resolve());
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Check now" })); });
  expect(screen.getByText(/We could not find the record yet/)).toBeInTheDocument();

  api.checkNow.mockRejectedValueOnce(Object.assign(new Error("limited"), { status: 429, retryAfter: 42 }));
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Check now" })); });
  expect(toast.error).toHaveBeenCalledWith("Checked recently. Try again in 42 seconds.");
  panel.unmount();
});

it("is translated into Romanian", async () => {
  await i18n.changeLanguage("ro");
  try {
    const panel = render(<DomainOwnershipPanel domainId="d1" onVerified={() => {}} />);
    await act(() => Promise.resolve());
    expect(screen.getByText("Verificați că dețineți acest domeniu")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Verificați acum" })).toBeInTheDocument();
    panel.unmount();
  } finally {
    await i18n.changeLanguage("en");
  }
});

it("keeps the mail warning and allows retry after a load error", async () => {
  api.get.mockRejectedValueOnce(new Error("offline"));
  const panel = render(<DomainOwnershipPanel domainId="d1" onVerified={() => {}} />);
  await act(() => Promise.resolve());
  expect(screen.getByText(/Mail for this domain stays off/)).toBeInTheDocument();
  expect(screen.getByRole("alert")).toHaveTextContent("Could not check the domain");
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Retry" })); });
  expect(screen.getByText("_phpanel-verify.example.test")).toBeInTheDocument();
  panel.unmount();
});
